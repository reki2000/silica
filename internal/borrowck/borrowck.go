package borrowck

import (
	"fmt"
	"strings"

	"silica/internal/hir"
	"silica/internal/span"
)

// Check runs all static safety and borrow checks over prog, appending any
// diagnostics (E0301, E0302, E0305, E0306, E0308) to diags.
func Check(prog *hir.Program, diags *span.DiagBag) {
	if prog == nil || diags == nil {
		return
	}
	seen := make(map[diagKey]bool)
	emit := func(d span.Diagnostic) {
		var sp span.Span
		if len(d.Labels) > 0 {
			sp = d.Labels[0].Span
		}
		k := diagKey{
			code:  d.Code,
			file:  sp.File,
			start: sp.Start,
			end:   sp.End,
			msg:   d.Message,
		}
		if seen[k] {
			return
		}
		seen[k] = true
		diags.Add(d)
	}

	// 1. Second-class borrow check (E0301) on struct fields and enum payloads.
	checkSecondClassDecls(prog, emit)

	// 2. Per-function ownership, borrow/view exclusivity, become, and unsafe checks.
	for _, fn := range prog.Funcs {
		if fn == nil || fn.Body == nil {
			continue
		}
		fc := newFnChecker(prog, fn, emit)
		fc.checkFunc()
	}
}

type diagKey struct {
	code  string
	file  span.FileID
	start uint32
	end   uint32
	msg   string
}

func checkSecondClassDecls(prog *hir.Program, emit func(span.Diagnostic)) {
	for _, sname := range prog.StructOrder {
		sd := prog.Structs[sname]
		if sd == nil {
			continue
		}
		for _, fname := range sd.Order {
			fd := sd.Fields[fname]
			if fd == nil || fd.Type == nil {
				continue
			}
			if bad := findSecondClassType(fd.Type); bad != nil {
				emit(span.Diagnostic{
					Code:     "E0301",
					Severity: span.SeverityError,
					Message:  fmt.Sprintf("second-class borrow type `%s` cannot be stored in struct `%s` field `%s`", bad.String(), sd.Name, fd.Name),
					Labels: []span.Label{
						{Span: fd.Span, Message: fmt.Sprintf("field has second-class type `%s`", bad.String()), Primary: true},
					},
					Help: "slices (`[]T`, `mut []T`) and `view` types may only be used as parameters or local borrows, not stored in structs or enums",
				})
			}
		}
	}

	for _, ename := range prog.EnumOrder {
		ed := prog.Enums[ename]
		if ed == nil || !ed.HasPayloads {
			continue
		}
		for _, v := range ed.Variants {
			if v == nil {
				continue
			}
			for _, pt := range v.Payloads {
				if bad := findSecondClassType(pt); bad != nil {
					emit(span.Diagnostic{
						Code:     "E0301",
						Severity: span.SeverityError,
						Message:  fmt.Sprintf("second-class borrow type `%s` cannot be stored in enum `%s` variant `%s` payload", bad.String(), ed.Name, v.Name),
						Labels: []span.Label{
							{Span: v.Span, Message: fmt.Sprintf("variant payload has second-class type `%s`", bad.String()), Primary: true},
						},
						Help: "slices (`[]T`, `mut []T`) and `view` types may only be used as parameters or local borrows, not stored in structs or enums",
					})
				}
			}
		}
	}
}

func findSecondClassType(t *hir.Type) *hir.Type {
	if t == nil {
		return nil
	}
	if t.IsSecondClass() {
		return t
	}
	switch t.Kind {
	case hir.TypeArray, hir.TypeOwn, hir.TypeList:
		return findSecondClassType(t.Elem)
	case hir.TypeMap:
		if bad := findSecondClassType(t.Key); bad != nil {
			return bad
		}
		return findSecondClassType(t.Val)
	case hir.TypeUnion:
		for _, m := range t.Members {
			if bad := findSecondClassType(m); bad != nil {
				return bad
			}
		}
		return nil
	case hir.TypeTuple:
		for _, el := range t.Elems {
			if bad := findSecondClassType(el); bad != nil {
				return bad
			}
		}
		return nil
	default:
		return nil
	}
}

type varInfo struct {
	id        int
	name      string
	typ       *hir.Type
	declSpan  span.Span
	ownsDrop  bool
	isLinear  bool
	isSelf    bool
	isParam   bool
	paramMode hir.ParamMode
}

type movedPath struct {
	path AccessPath
	span span.Span
}

type varMoveState struct {
	maybeMoved bool
	defMoved   bool
	movedAt    span.Span
	movedPaths []movedPath
}

func (s varMoveState) clone() varMoveState {
	cp := varMoveState{
		maybeMoved: s.maybeMoved,
		defMoved:   s.defMoved,
		movedAt:    s.movedAt,
	}
	if len(s.movedPaths) > 0 {
		cp.movedPaths = make([]movedPath, len(s.movedPaths))
		copy(cp.movedPaths, s.movedPaths)
	}
	return cp
}

type borrowPath struct {
	rootVarID int // variable ID of root identifier, or -1 if rooted through a raw pointer
	path      AccessPath
	viewName  string // non-empty when derived from a view projection
}

func borrowPathsOverlap(a, b borrowPath) bool {
	if a.rootVarID != b.rootVarID {
		return false
	}
	return Overlaps(a.path, b.path)
}

type activeBorrow struct {
	varID      int // owning variable ID, or -1 for synthetic loop iteration borrows
	name       string
	originSpan span.Span
	lastUse    int
	reads      []borrowPath
	writes     []borrowPath
}

type borrowFrame struct {
	borrows []*activeBorrow
}

type flowState struct {
	moves map[int]varMoveState
	taint map[int]span.Span
}

type loopCtx struct {
	scopeDepth     int
	breakStates    []flowState
	continueStates []flowState
}

type fnChecker struct {
	prog      *hir.Program
	fn        *hir.FuncDef
	emit      func(span.Diagnostic)
	inUnsafe  bool
	nextVarID int
	vars      map[int]*varInfo
	scopes    []map[string]int
	moves     map[int]varMoveState
	// moves of plain data, which `.clone` would copy, by the place of the move
	clonableMoves map[span.Span]bool
	taint         map[int]span.Span
	borrowFrames  []*borrowFrame
	scopeFrames   []*borrowFrame // active `thread.scope` borrow frames
	scopeDepths   []int          // scope depth at entry of each `thread.scope`
	loops         []*loopCtx
	diverged      bool
}

func newFnChecker(prog *hir.Program, fn *hir.FuncDef, emit func(span.Diagnostic)) *fnChecker {
	return &fnChecker{
		prog:     prog,
		fn:       fn,
		emit:     emit,
		inUnsafe: fn.IsUnsafe,
		vars:     make(map[int]*varInfo),
		moves:    make(map[int]varMoveState),
		taint:    make(map[int]span.Span),
	}
}

func (fc *fnChecker) checkFunc() {
	fc.checkBorrowReturnSignature()
	fc.pushScope()
	for _, p := range fc.fn.Params {
		if p == nil {
			continue
		}
		ownsDrop := p.Mode == hir.ModeMove && fc.prog.NeedsDrop(p.Type)
		fc.defineVar(p.Name, p.Type, p.Span, ownsDrop, p.IsSelf, true, p.Mode)
	}
	fc.checkBlockWithTailHook(fc.fn.Body, false, func(tail hir.Expr) {
		if findSecondClassType(fc.fn.ReturnType) != nil {
			fc.checkReturnedBorrow(tail)
		}
	})
	fc.popScope()
}

// checkBorrowReturnSignature enforces unambiguous borrow origin for functions
// returning a second-class borrow (`[]T`, `mut []T`, `view`, or a tuple/union
// containing one): must be a method on `self` or a free function with at most
// one borrowed parameter.
func (fc *fnChecker) checkBorrowReturnSignature() {
	if fc.fn == nil || findSecondClassType(fc.fn.ReturnType) == nil {
		return
	}
	hasSelf := false
	borrowedParams := 0
	for _, p := range fc.fn.Params {
		if p == nil {
			continue
		}
		if p.IsSelf {
			hasSelf = true
			break
		}
		if p.Mode == hir.ModeMut || findSecondClassType(p.Type) != nil || !fc.prog.IsCopy(p.Type) {
			borrowedParams++
		}
	}
	if !hasSelf && borrowedParams > 1 {
		fc.emit(span.Diagnostic{
			Code:     "E0301",
			Severity: span.SeverityError,
			Message:  fmt.Sprintf("function `%s` returns borrow `%s` with ambiguous origin (%d borrowed parameters)", fc.fn.Name, fc.fn.ReturnType.String(), borrowedParams),
			Labels: []span.Label{
				{Span: fc.fn.Span, Message: "ambiguous borrow return", Primary: true},
			},
			Help: "make this a method on `self` or take a single borrowed parameter",
		})
	}
}

func (fc *fnChecker) checkReturnedBorrow(val hir.Expr) {
	if val == nil {
		return
	}
	if origin, escapes := fc.exprLocalEscapeOrigin(val); escapes {
		labels := []span.Label{
			{Span: val.ExprSpan(), Message: "cannot return borrow derived from a local variable", Primary: true},
		}
		if origin != (span.Span{}) && origin != val.ExprSpan() {
			labels = append(labels, span.Label{
				Span:    origin,
				Message: "local variable borrowed here",
			})
		}
		fc.emit(span.Diagnostic{
			Code:     "E0301",
			Severity: span.SeverityError,
			Message:  fmt.Sprintf("cannot return borrow derived from a local variable in `%s`", fc.fn.Name),
			Labels:   labels,
		})
	}
}

func (fc *fnChecker) pushScope() {
	fc.scopes = append(fc.scopes, make(map[string]int))
}

func (fc *fnChecker) popScope() {
	if len(fc.scopes) == 0 {
		return
	}
	top := fc.scopes[len(fc.scopes)-1]
	if !fc.diverged {
		fc.checkLinearConsumedInScope(top, fc.fn.Span, "leaving scope")
	}
	fc.scopes = fc.scopes[:len(fc.scopes)-1]
	for _, id := range top {
		delete(fc.moves, id)
		delete(fc.taint, id)
	}
}

func (fc *fnChecker) structHasLinearField(name string) bool {
	sd := fc.prog.Structs[name]
	if sd == nil {
		return false
	}
	for _, fn := range sd.Order {
		if fc.prog.IsLinear(sd.Fields[fn].Type) {
			return true
		}
	}
	return false
}

func (fc *fnChecker) checkLinearConsumedInScope(sc map[string]int, at span.Span, ctx string) {
	for _, id := range sc {
		v := fc.vars[id]
		if v == nil || !v.isLinear {
			continue
		}
		if !fc.moves[id].defMoved {
			sp := v.declSpan
			if at != (span.Span{}) && ctx != "leaving scope" {
				sp = at
			}
			fc.emit(span.Diagnostic{
				Code:     "E0315",
				Severity: span.SeverityError,
				Message:  fmt.Sprintf("linear value `%s` of type `%s` must be consumed before %s", v.name, v.typ.String(), ctx),
				Labels: []span.Label{
					{Span: sp, Message: fmt.Sprintf("`%s` is not consumed here", v.name), Primary: true},
					{Span: v.declSpan, Message: fmt.Sprintf("linear value `%s` declared here", v.name)},
				},
				Help: "pass `move " + v.name + "` to a consuming method or function before exiting",
			})
		}
	}
}

func (fc *fnChecker) checkAllLinearConsumed(at span.Span, ctx string) {
	for i := len(fc.scopes) - 1; i >= 0; i-- {
		fc.checkLinearConsumedInScope(fc.scopes[i], at, ctx)
	}
}

func (fc *fnChecker) checkLinearConsumedSince(minDepth int, at span.Span, ctx string) {
	for i := len(fc.scopes) - 1; i >= minDepth && i >= 0; i-- {
		fc.checkLinearConsumedInScope(fc.scopes[i], at, ctx)
	}
}

func (fc *fnChecker) defineVar(
	name string,
	typ *hir.Type,
	declSpan span.Span,
	ownsDrop bool,
	isSelf bool,
	isParam bool,
	paramMode hir.ParamMode,
) *varInfo {
	fc.nextVarID++
	id := fc.nextVarID
	isLinear := (!isParam || paramMode == hir.ModeMove) && fc.prog.IsLinear(typ)
	if isLinear && isSelf && paramMode == hir.ModeMove && typ != nil && typ.Kind == hir.TypeStruct {
		// A `move self` method on a `@linear` struct is the consumer of `self`
		// unless `self` contains inner `@linear` fields that must still be consumed.
		if !fc.structHasLinearField(typ.Name) {
			isLinear = false
		}
	}
	v := &varInfo{
		id:        id,
		name:      name,
		typ:       typ,
		declSpan:  declSpan,
		ownsDrop:  ownsDrop,
		isLinear:  isLinear,
		isSelf:    isSelf,
		isParam:   isParam,
		paramMode: paramMode,
	}
	fc.vars[id] = v
	if len(fc.scopes) > 0 && name != "" && name != "_" {
		fc.scopes[len(fc.scopes)-1][name] = id
	}
	return v
}

func (fc *fnChecker) lookupVar(name string) *varInfo {
	for i := len(fc.scopes) - 1; i >= 0; i-- {
		if id, ok := fc.scopes[i][name]; ok {
			return fc.vars[id]
		}
	}
	return nil
}

func (fc *fnChecker) snapshot() flowState {
	m := make(map[int]varMoveState, len(fc.moves))
	for k, v := range fc.moves {
		m[k] = v.clone()
	}
	t := make(map[int]span.Span, len(fc.taint))
	for k, v := range fc.taint {
		t[k] = v
	}
	return flowState{moves: m, taint: t}
}

func (fc *fnChecker) restore(st flowState) {
	m := make(map[int]varMoveState, len(st.moves))
	for k, v := range st.moves {
		m[k] = v.clone()
	}
	t := make(map[int]span.Span, len(st.taint))
	for k, v := range st.taint {
		t[k] = v
	}
	fc.moves = m
	fc.taint = t
}

func mergeStates(states []flowState) flowState {
	out := flowState{
		moves: make(map[int]varMoveState),
		taint: make(map[int]span.Span),
	}
	if len(states) == 0 {
		return out
	}

	allMoveIDs := make(map[int]bool)
	for _, st := range states {
		for id := range st.moves {
			allMoveIDs[id] = true
		}
	}
	for id := range allMoveIDs {
		var merged varMoveState
		merged.defMoved = true
		seenPaths := make(map[string]bool)
		for _, st := range states {
			vm := st.moves[id]
			if vm.maybeMoved {
				merged.maybeMoved = true
				if merged.movedAt == (span.Span{}) {
					merged.movedAt = vm.movedAt
				}
			}
			if !vm.defMoved {
				merged.defMoved = false
			}
			for _, mp := range vm.movedPaths {
				key := mp.path.String()
				if !seenPaths[key] {
					seenPaths[key] = true
					merged.movedPaths = append(merged.movedPaths, mp)
				}
			}
		}
		if merged.maybeMoved || merged.defMoved || len(merged.movedPaths) > 0 {
			out.moves[id] = merged
		}
	}

	for _, st := range states {
		for id, sp := range st.taint {
			if _, exists := out.taint[id]; !exists {
				out.taint[id] = sp
			}
		}
	}
	return out
}

func stateChanged(oldState, newState flowState) bool {
	for id, nv := range newState.moves {
		ov := oldState.moves[id]
		if nv.maybeMoved && !ov.maybeMoved {
			return true
		}
		if ov.defMoved && !nv.defMoved {
			return true
		}
		if len(nv.movedPaths) > len(ov.movedPaths) {
			seen := make(map[string]bool, len(ov.movedPaths))
			for _, mp := range ov.movedPaths {
				seen[mp.path.String()] = true
			}
			for _, mp := range nv.movedPaths {
				if !seen[mp.path.String()] {
					return true
				}
			}
		}
	}
	for id, ov := range oldState.moves {
		if ov.defMoved && !newState.moves[id].defMoved {
			return true
		}
	}
	for id := range newState.taint {
		if _, ok := oldState.taint[id]; !ok {
			return true
		}
	}
	return false
}

// --- Blocks and Statements ---

func (fc *fnChecker) checkBlock(blk *hir.Block) {
	fc.checkBlockValue(blk, false)
}

func (fc *fnChecker) checkBlockValue(blk *hir.Block, isConsume bool) {
	fc.checkBlockWithTailHook(blk, isConsume, nil)
}

func (fc *fnChecker) checkBlockWithTailHook(blk *hir.Block, isConsume bool, onTail func(hir.Expr)) {
	if blk == nil {
		return
	}
	fc.pushScope()
	frame := &borrowFrame{}
	fc.borrowFrames = append(fc.borrowFrames, frame)

	for i, stmt := range blk.Stmts {
		if fc.diverged {
			break
		}
		fc.checkStmt(blk, i, stmt, frame)
		fc.expireBorrows(frame, i)
	}
	if !fc.diverged && blk.TailExpr != nil {
		fc.checkExpr(blk.TailExpr, isConsume)
		if onTail != nil {
			onTail(blk.TailExpr)
		}
		fc.expireBorrows(frame, len(blk.Stmts))
	}

	fc.borrowFrames = fc.borrowFrames[:len(fc.borrowFrames)-1]
	fc.popScope()
}

func (fc *fnChecker) expireBorrows(frame *borrowFrame, stmtIdx int) {
	if len(frame.borrows) == 0 {
		return
	}
	kept := frame.borrows[:0]
	for _, b := range frame.borrows {
		if b.lastUse > stmtIdx {
			kept = append(kept, b)
		}
	}
	frame.borrows = kept
}

func (fc *fnChecker) checkStmt(blk *hir.Block, idx int, stmt hir.Stmt, frame *borrowFrame) {
	switch s := stmt.(type) {
	case *hir.LetStmt:
		// Check initializer against existing borrows and move state first.
		fc.checkExpr(s.Init, true)
		reads, writes, isBorrow := fc.extractLocalBorrow(s.Init)
		taintSpan, isTainted := fc.exprLocalEscapeOrigin(s.Init)

		ownsDrop := fc.prog.NeedsDrop(s.Type)
		if (s.Name == "" || s.Name == "_") && fc.prog.IsLinear(s.Type) {
			fc.emit(span.Diagnostic{
				Code:     "E0315",
				Severity: span.SeverityError,
				Message:  fmt.Sprintf("linear value of type `%s` cannot be discarded with `_`", s.Type.String()),
				Labels: []span.Label{
					{Span: s.Span, Message: "linear value discarded here", Primary: true},
				},
			})
		}
		v := fc.defineVar(s.Name, s.Type, s.Span, ownsDrop, false, false, hir.ModeMove)
		if s.Init == nil && (ownsDrop || v.isLinear) {
			// Uninitialized NeedsDrop/linear local is not yet live until assigned.
			fc.moves[v.id] = varMoveState{defMoved: true}
		}
		if isTainted {
			fc.taint[v.id] = taintSpan
		}
		if isBorrow {
			lastUse := findLastUseInBlock(blk, idx, s.Name)
			if lastUse > idx {
				frame.borrows = append(frame.borrows, &activeBorrow{
					varID:      v.id,
					name:       s.Name,
					originSpan: s.Init.ExprSpan(),
					lastUse:    lastUse,
					reads:      reads,
					writes:     writes,
				})
			}
		}

	case *hir.LetTupleStmt:
		fc.checkExpr(s.Init, true)
		tupleLit, isLit := s.Init.(*hir.TupleLitExpr)
		initTaint, hasInitTaint := fc.exprLocalEscapeOrigin(s.Init)
		elemBorrows := fc.extractTupleElementBorrows(s.Init, len(s.Names))
		for i, name := range s.Names {
			var typ *hir.Type
			if i < len(s.Types) {
				typ = s.Types[i]
			}
			if name == "" || name == "_" {
				if fc.prog.IsLinear(typ) {
					fc.emit(span.Diagnostic{
						Code:     "E0315",
						Severity: span.SeverityError,
						Message:  fmt.Sprintf("linear value of type `%s` cannot be discarded with `_`", typ.String()),
						Labels: []span.Label{
							{Span: s.Span, Message: "linear value discarded here", Primary: true},
						},
					})
				}
				continue
			}
			ownsDrop := fc.prog.NeedsDrop(typ)
			v := fc.defineVar(name, typ, s.Span, ownsDrop, false, false, hir.ModeMove)
			if isLit && i < len(tupleLit.Elems) {
				if orig, ok := fc.exprLocalEscapeOrigin(tupleLit.Elems[i]); ok {
					fc.taint[v.id] = orig
				}
			} else if hasInitTaint {
				fc.taint[v.id] = initTaint
			}
			if i < len(elemBorrows) && (len(elemBorrows[i].reads) > 0 || len(elemBorrows[i].writes) > 0) {
				lastUse := findLastUseInBlock(blk, idx, name)
				if lastUse > idx {
					frame.borrows = append(frame.borrows, &activeBorrow{
						varID:      v.id,
						name:       name,
						originSpan: s.Init.ExprSpan(),
						lastUse:    lastUse,
						reads:      elemBorrows[i].reads,
						writes:     elemBorrows[i].writes,
					})
				}
			}
		}

	case *hir.ReturnStmt:
		if s.Value != nil {
			fc.checkExpr(s.Value, true)
			if findSecondClassType(fc.fn.ReturnType) != nil {
				fc.checkReturnedBorrow(s.Value)
			}
			fc.checkNoScopedHandleEscape(s.Value, s.Span)
		}
		fc.checkAllLinearConsumed(s.Span, "returning from function")
		fc.diverged = true

	case *hir.BecomeStmt:
		if s.Call != nil {
			// Check the call itself (unsafe, exclusivity, moves) first, so
			// `become next(move x)` marks `x` moved before the live-drop check.
			fc.checkCall(s.Call)
			for _, arg := range s.Call.Args {
				if origin, escapes := fc.exprLocalEscapeOrigin(arg); escapes {
					labels := []span.Label{
						{Span: arg.ExprSpan(), Message: "local borrow escapes across `become`", Primary: true},
					}
					if origin != (span.Span{}) && origin != arg.ExprSpan() {
						labels = append(labels, span.Label{
							Span:    origin,
							Message: "local borrow created here",
						})
					}
					fc.emit(span.Diagnostic{
						Code:     "E0306",
						Severity: span.SeverityError,
						Message:  "`become` cannot pass a pointer or borrow derived from a local variable (stack frame is discarded before tail call)",
						Labels:   labels,
					})
				}
			}
		}
		// Reject `become` if any owned NeedsDrop local may still be live.
		fc.checkNoLiveDropAtBecome(s.Span)
		fc.diverged = true

	case *hir.BreakStmt:
		if n := len(fc.loops); n > 0 {
			fc.checkLinearConsumedSince(fc.loops[n-1].scopeDepth, s.Span, "breaking out of loop")
			fc.loops[n-1].breakStates = append(fc.loops[n-1].breakStates, fc.snapshot())
		}
		fc.diverged = true

	case *hir.ContinueStmt:
		if n := len(fc.loops); n > 0 {
			fc.checkLinearConsumedSince(fc.loops[n-1].scopeDepth, s.Span, "continuing loop")
			fc.loops[n-1].continueStates = append(fc.loops[n-1].continueStates, fc.snapshot())
		}
		fc.diverged = true

	case *hir.DeferStmt:
		fc.checkBlock(s.Body)

	case *hir.WhileStmt:
		fc.checkWhile(s)

	case *hir.ForInStmt:
		fc.checkForIn(s)

	case *hir.ForClauseStmt:
		fc.checkForClause(s)

	case *hir.AssignStmt:
		fc.checkAssign(blk, idx, s, frame)

	case *hir.ExprStmt:
		fc.checkExpr(s.Expr, false)
	}
}

func (fc *fnChecker) checkWhile(s *hir.WhileStmt) {
	entry := fc.snapshot()
	fc.checkExpr(s.Cond, false)
	afterCond := fc.snapshot()

	// Run iteration 1.
	lc := &loopCtx{scopeDepth: len(fc.scopes)}
	fc.loops = append(fc.loops, lc)
	fc.diverged = false
	fc.checkBlock(s.Body)
	bodyDiv := fc.diverged
	endState := fc.snapshot()
	fc.loops = fc.loops[:len(fc.loops)-1]

	backStates := make([]flowState, 0, len(lc.continueStates)+2)
	backStates = append(backStates, entry)
	backStates = append(backStates, lc.continueStates...)
	if !bodyDiv {
		backStates = append(backStates, endState)
	}
	nextEntry := mergeStates(backStates)

	finalAfterCond := afterCond
	breakStates := lc.breakStates
	if stateChanged(entry, nextEntry) {
		fc.restore(nextEntry)
		fc.diverged = false
		fc.checkExpr(s.Cond, false)
		finalAfterCond = fc.snapshot()

		lc2 := &loopCtx{scopeDepth: len(fc.scopes)}
		fc.loops = append(fc.loops, lc2)
		fc.checkBlock(s.Body)
		bodyDiv2 := fc.diverged
		endState2 := fc.snapshot()
		fc.loops = fc.loops[:len(fc.loops)-1]

		backStates2 := make([]flowState, 0, len(lc2.continueStates)+2)
		backStates2 = append(backStates2, nextEntry)
		backStates2 = append(backStates2, lc2.continueStates...)
		if !bodyDiv2 {
			backStates2 = append(backStates2, endState2)
		}
		nextEntry = mergeStates(backStates2)
		breakStates = append(breakStates, lc2.breakStates...)
	}

	exitStates := make([]flowState, 0, len(breakStates)+2)
	exitStates = append(exitStates, finalAfterCond, nextEntry)
	exitStates = append(exitStates, breakStates...)
	fc.restore(mergeStates(exitStates))
	fc.diverged = false
}

func (fc *fnChecker) checkForIn(s *hir.ForInStmt) {
	var iterFrame *borrowFrame
	if s.IterKind == hir.ForIterRange {
		fc.checkExpr(s.Lo, false)
		fc.checkExpr(s.Hi, false)
	} else {
		fc.checkExpr(s.Coll, false)
		if bp, ok := fc.iterBorrowPath(s.Coll); ok {
			iterFrame = &borrowFrame{
				borrows: []*activeBorrow{{
					varID:      -1,
					name:       bp.path.String(),
					originSpan: s.Coll.ExprSpan(),
					lastUse:    1 << 30,
					reads:      []borrowPath{bp},
				}},
			}
		}
	}

	entry := fc.snapshot()
	fc.pushScope()
	if s.KeyVar != "" && s.KeyVar != "_" {
		fc.defineVar(s.KeyVar, hir.UsizeType(), s.Span, false, false, false, hir.ModeRead)
	}
	if s.ValVar != "" && s.ValVar != "_" {
		fc.defineVar(s.ValVar, s.ValType, s.Span, false, false, false, hir.ModeRead)
	}
	if iterFrame != nil {
		fc.borrowFrames = append(fc.borrowFrames, iterFrame)
	}

	lc := &loopCtx{scopeDepth: len(fc.scopes)}
	fc.loops = append(fc.loops, lc)
	fc.diverged = false
	fc.checkBlock(s.Body)
	bodyDiv := fc.diverged
	endState := fc.snapshot()
	fc.loops = fc.loops[:len(fc.loops)-1]

	backStates := make([]flowState, 0, len(lc.continueStates)+2)
	backStates = append(backStates, entry)
	backStates = append(backStates, lc.continueStates...)
	if !bodyDiv {
		backStates = append(backStates, endState)
	}
	nextEntry := mergeStates(backStates)

	breakStates := lc.breakStates
	if stateChanged(entry, nextEntry) {
		fc.restore(nextEntry)
		lc2 := &loopCtx{scopeDepth: len(fc.scopes)}
		fc.loops = append(fc.loops, lc2)
		fc.diverged = false
		fc.checkBlock(s.Body)
		bodyDiv2 := fc.diverged
		endState2 := fc.snapshot()
		fc.loops = fc.loops[:len(fc.loops)-1]

		backStates2 := make([]flowState, 0, len(lc2.continueStates)+2)
		backStates2 = append(backStates2, nextEntry)
		backStates2 = append(backStates2, lc2.continueStates...)
		if !bodyDiv2 {
			backStates2 = append(backStates2, endState2)
		}
		nextEntry = mergeStates(backStates2)
		breakStates = append(breakStates, lc2.breakStates...)
	}

	if iterFrame != nil {
		fc.borrowFrames = fc.borrowFrames[:len(fc.borrowFrames)-1]
	}

	exitStates := make([]flowState, 0, len(breakStates)+2)
	exitStates = append(exitStates, entry, nextEntry)
	exitStates = append(exitStates, breakStates...)
	fc.restore(mergeStates(exitStates))
	fc.popScope()
	fc.diverged = false
}

func (fc *fnChecker) iterBorrowPath(coll hir.Expr) (borrowPath, bool) {
	if coll == nil {
		return borrowPath{}, false
	}
	if p, ok := exprToPath(coll); ok {
		return fc.makeBorrowPath(coll, p), true
	}
	switch c := coll.(type) {
	case *hir.CollOpExpr:
		if c.Op == hir.ListAsSlice && c.Receiver != nil {
			if p, ok := exprToPath(c.Receiver); ok {
				return fc.makeBorrowPath(c.Receiver, p), true
			}
		}
	case *hir.StringOpExpr:
		if c.Op == hir.StrAsBytes && c.Receiver != nil {
			if p, ok := exprToPath(c.Receiver); ok {
				return fc.makeBorrowPath(c.Receiver, p), true
			}
		}
	}
	return borrowPath{}, false
}

func (fc *fnChecker) checkForClause(s *hir.ForClauseStmt) {
	fc.pushScope()
	frame := &borrowFrame{}
	fc.borrowFrames = append(fc.borrowFrames, frame)

	if s.Init != nil {
		if ls, ok := s.Init.(*hir.LetStmt); ok {
			fc.checkExpr(ls.Init, true)
			reads, writes, isBorrow := fc.extractLocalBorrow(ls.Init)
			taintSpan, isTainted := fc.exprLocalEscapeOrigin(ls.Init)
			ownsDrop := fc.prog.NeedsDrop(ls.Type)
			v := fc.defineVar(ls.Name, ls.Type, ls.Span, ownsDrop, false, false, hir.ModeMove)
			if ls.Init == nil && ownsDrop {
				fc.moves[v.id] = varMoveState{defMoved: true}
			}
			if isTainted {
				fc.taint[v.id] = taintSpan
			}
			if isBorrow {
				frame.borrows = append(frame.borrows, &activeBorrow{
					varID:      v.id,
					name:       ls.Name,
					originSpan: ls.Init.ExprSpan(),
					lastUse:    1 << 30,
					reads:      reads,
					writes:     writes,
				})
			}
		} else {
			synth := &hir.Block{Stmts: []hir.Stmt{s.Init}}
			fc.checkStmt(synth, 0, s.Init, frame)
		}
	}

	runPass := func(passEntry flowState) (afterCond flowState, nextEntry flowState, breaks []flowState) {
		fc.restore(passEntry)
		fc.diverged = false
		if s.Cond != nil {
			fc.checkExpr(s.Cond, false)
		}
		afterCond = fc.snapshot()

		lc := &loopCtx{scopeDepth: len(fc.scopes)}
		fc.loops = append(fc.loops, lc)
		fc.checkBlock(s.Body)
		bodyDiv := fc.diverged
		endState := fc.snapshot()
		fc.loops = fc.loops[:len(fc.loops)-1]

		postEntries := make([]flowState, 0, len(lc.continueStates)+1)
		postEntries = append(postEntries, lc.continueStates...)
		if !bodyDiv {
			postEntries = append(postEntries, endState)
		}
		backStates := make([]flowState, 0, 2)
		backStates = append(backStates, passEntry)
		if len(postEntries) > 0 {
			fc.restore(mergeStates(postEntries))
			fc.diverged = false
			if s.Post != nil {
				synth := &hir.Block{Stmts: []hir.Stmt{s.Post}}
				fc.checkStmt(synth, 0, s.Post, frame)
			}
			if !fc.diverged {
				backStates = append(backStates, fc.snapshot())
			}
		}
		return afterCond, mergeStates(backStates), lc.breakStates
	}

	entry := fc.snapshot()
	finalAfterCond, nextEntry, breakStates := runPass(entry)
	if stateChanged(entry, nextEntry) {
		var breakStates2 []flowState
		finalAfterCond, nextEntry, breakStates2 = runPass(nextEntry)
		breakStates = append(breakStates, breakStates2...)
	}

	fc.borrowFrames = fc.borrowFrames[:len(fc.borrowFrames)-1]

	exitStates := make([]flowState, 0, len(breakStates)+2)
	exitStates = append(exitStates, finalAfterCond, nextEntry)
	exitStates = append(exitStates, breakStates...)
	fc.restore(mergeStates(exitStates))
	fc.popScope()
	fc.diverged = false
}

func (fc *fnChecker) checkAssign(blk *hir.Block, idx int, s *hir.AssignStmt, frame *borrowFrame) {
	// Evaluate RHS first so `x = move x` checks `x` before clearing moved state.
	fc.checkExpr(s.RHS, s.Op == hir.AssignEq)

	if s.Op == hir.AssignEq {
		if id, ok := s.LHS.(*hir.IdentExpr); ok && !id.IsConst {
			if p, pok := exprToPath(s.LHS); pok {
				bp := fc.makeBorrowPath(s.LHS, p)
				fc.checkAccessAgainstActiveBorrows(nil, []borrowPath{bp}, s.LHS.ExprSpan())
			}
			if v := fc.lookupVar(id.Name); v != nil {
				if v.isLinear && !fc.moves[v.id].defMoved {
					fc.emit(span.Diagnostic{
						Code:     "E0315",
						Severity: span.SeverityError,
						Message:  fmt.Sprintf("cannot overwrite unconsumed linear value `%s` of type `%s`", v.name, v.typ.String()),
						Labels: []span.Label{
							{Span: s.LHS.ExprSpan(), Message: fmt.Sprintf("`%s` must be consumed before reassignment", v.name), Primary: true},
						},
					})
				}
				// Whole-variable re-assignment restores moved state.
				delete(fc.moves, v.id)
				if origin, tainted := fc.exprLocalEscapeOrigin(s.RHS); tainted {
					fc.taint[v.id] = origin
				} else {
					delete(fc.taint, v.id)
				}
				fc.updateBorrowOnAssign(blk, idx, v, s.RHS, frame)
			}
			return
		}
	}

	// Field, index, deref, or compound assignment.
	fc.checkPlaceSubExprs(s.LHS)
	if p, ok := exprToPath(s.LHS); ok {
		if isDirectPlace(s.LHS) {
			if s.Op == hir.AssignEq {
				// Plain `=` may refill a previously moved field/subpath as long
				// as no strict parent path (or the whole variable) is moved.
				fc.checkParentPathNotMoved(s.LHS, p)
				if fc.prog.IsLinear(s.LHS.ExprType()) && !fc.isPathMoved(s.LHS, p) {
					fc.emit(span.Diagnostic{
						Code:     "E0315",
						Severity: span.SeverityError,
						Message:  fmt.Sprintf("cannot overwrite unconsumed linear field `%s`", p.String()),
						Labels: []span.Label{
							{Span: s.LHS.ExprSpan(), Message: fmt.Sprintf("`%s` must be consumed before reassignment", p.String()), Primary: true},
						},
					})
				}
			} else {
				fc.checkPathNotMoved(s.LHS, p)
			}
		}
		bp := fc.makeBorrowPath(s.LHS, p)
		fc.checkAccessAgainstActiveBorrows(nil, []borrowPath{bp}, s.LHS.ExprSpan())
		// Re-assigning a whole previously moved sub-path clears moved paths covered by it.
		if s.Op == hir.AssignEq && isDirectPlace(s.LHS) {
			fc.clearMovedSubpath(s.LHS, p)
		}
	}
}

func (fc *fnChecker) updateBorrowOnAssign(blk *hir.Block, idx int, v *varInfo, rhs hir.Expr, frame *borrowFrame) {
	reads, writes, isBorrow := fc.extractLocalBorrow(rhs)
	for i, b := range frame.borrows {
		if b.varID == v.id {
			if isBorrow {
				b.reads = reads
				b.writes = writes
				b.originSpan = rhs.ExprSpan()
				b.lastUse = findLastUseInBlock(blk, idx, v.name)
			} else {
				frame.borrows = append(frame.borrows[:i], frame.borrows[i+1:]...)
			}
			return
		}
	}
	if isBorrow {
		for _, outer := range fc.borrowFrames {
			if outer == frame {
				continue
			}
			for _, b := range outer.borrows {
				if b.varID == v.id {
					b.reads = append(b.reads, reads...)
					b.writes = append(b.writes, writes...)
					return
				}
			}
		}
		lastUse := findLastUseInBlock(blk, idx, v.name)
		if lastUse > idx {
			frame.borrows = append(frame.borrows, &activeBorrow{
				varID:      v.id,
				name:       v.name,
				originSpan: rhs.ExprSpan(),
				lastUse:    lastUse,
				reads:      reads,
				writes:     writes,
			})
		}
	}
}

func (fc *fnChecker) checkNoLiveDropAtBecome(becomeSpan span.Span) {
	var live []*varInfo
	maxID := 0
	inScope := make(map[int]bool)
	for _, sc := range fc.scopes {
		for _, id := range sc {
			inScope[id] = true
			if id > maxID {
				maxID = id
			}
		}
	}
	for id := 1; id <= maxID; id++ {
		if !inScope[id] {
			continue
		}
		v := fc.vars[id]
		if v == nil || !v.ownsDrop {
			continue
		}
		vm := fc.moves[id]
		if !vm.defMoved {
			live = append(live, v)
		}
	}
	for _, v := range live {
		fc.emit(span.Diagnostic{
			Code:     "E0306",
			Severity: span.SeverityError,
			Message:  fmt.Sprintf("`become` cannot discard stack frame while owned value `%s` (`%s`) may still be live", v.name, v.typ.String()),
			Labels: []span.Label{
				{Span: becomeSpan, Message: "`become` discards this frame before dropping live owned values", Primary: true},
				{Span: v.declSpan, Message: fmt.Sprintf("`%s` declared here and not definitely moved before `become`", v.name)},
			},
			Help: fmt.Sprintf("consume or `move %s` before the `become` call", v.name),
		})
	}
}

// --- Expressions ---

func isMoveExpr(e hir.Expr) bool {
	_, ok := e.(*hir.MoveExpr)
	return ok
}

func (fc *fnChecker) checkExpr(expr hir.Expr, isConsume bool) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *hir.IntLitExpr, *hir.FloatLitExpr, *hir.StringLitExpr, *hir.CharLitExpr, *hir.BoolLitExpr, *hir.NoneExpr, *hir.EnumLitExpr, *hir.FnRefExpr, *hir.ErrorExpr:
		return

	case *hir.UnionWrapExpr:
		fc.checkExpr(e.Value, true)

	case *hir.TypeTestExpr:
		fc.checkExpr(e.Value, false)

	case *hir.NarrowMemberExpr:
		fc.checkExpr(e.Base, isConsume && !fc.prog.IsCopy(e.Type))

	case *hir.UnionSubsetExpr:
		fc.checkExpr(e.Base, isConsume && !fc.prog.IsCopy(e.Type))

	case *hir.CoalesceExpr:
		fc.checkExpr(e.Left, isConsume)
		afterLeft := fc.snapshot()
		leftDiv := fc.diverged
		fc.diverged = false
		fc.checkExpr(e.Right, isConsume)
		rightDiv := fc.diverged
		afterRight := fc.snapshot()
		if !rightDiv {
			fc.restore(mergeStates([]flowState{afterLeft, afterRight}))
		} else {
			fc.restore(afterLeft)
		}
		// The code after `??` runs whenever the left side has a value.
		fc.diverged = leftDiv

	case *hir.TryExpr:
		fc.checkExpr(e.Expr, true)
		fc.checkAllLinearConsumed(e.Span, "propagating error with `?`")

	case *hir.DivergeExpr:
		if rs, ok := e.Stmt.(*hir.ReturnStmt); ok {
			if rs.Value != nil {
				fc.checkExpr(rs.Value, true)
			}
			fc.checkAllLinearConsumed(e.Span, "returning from function")
		} else if _, ok := e.Stmt.(*hir.BreakStmt); ok {
			if n := len(fc.loops); n > 0 {
				fc.checkLinearConsumedSince(fc.loops[n-1].scopeDepth, e.Span, "breaking out of loop")
			}
		} else if _, ok := e.Stmt.(*hir.ContinueStmt); ok {
			if n := len(fc.loops); n > 0 {
				fc.checkLinearConsumedSince(fc.loops[n-1].scopeDepth, e.Span, "continuing loop")
			}
		} else if es, ok := e.Stmt.(*hir.ExprStmt); ok {
			fc.checkExpr(es.Expr, false)
		}
		fc.diverged = true

	case *hir.FStringExpr:
		for _, p := range e.Parts {
			if p.IsExpr {
				fc.checkExpr(p.Expr, false)
			}
		}
		fc.diverged = false

	case *hir.MoveExpr:
		fc.checkExpr(e.Value, true)

	case *hir.IdentExpr:
		if e.IsConst {
			return
		}
		if p, ok := exprToPath(e); ok {
			fc.checkPathNotMoved(e, p)
			bp := fc.makeBorrowPath(e, p)
			fc.checkAccessAgainstActiveBorrows([]borrowPath{bp}, nil, e.Span)
			if isConsume && !fc.prog.IsCopy(e.Type) {
				fc.markMoved(e, p)
			}
		}

	case *hir.FieldExpr:
		fc.checkPlaceSubExprs(e)
		if p, ok := exprToPath(e); ok {
			if isDirectPlace(e) {
				fc.checkPathNotMoved(e, p)
			}
			bp := fc.makeBorrowPath(e, p)
			fc.checkAccessAgainstActiveBorrows([]borrowPath{bp}, nil, e.Span)
			if isConsume && isDirectPlace(e) && !fc.prog.IsCopy(e.Type) {
				fc.markMoved(e, p)
			}
		}

	case *hir.PtrFieldExpr:
		if !fc.inUnsafe {
			fc.emit(span.Diagnostic{
				Code:     "E0308",
				Severity: span.SeverityError,
				Message:  "accessing a field through a raw pointer requires an `unsafe` block",
				Labels:   []span.Label{{Span: e.Span, Message: "raw pointer field access outside `unsafe`", Primary: true}},
			})
		}
		fc.checkExpr(e.Ptr, false)
		if p, ok := exprToPath(e); ok {
			bp := fc.makeBorrowPath(e, p)
			fc.checkAccessAgainstActiveBorrows([]borrowPath{bp}, nil, e.Span)
		}

	case *hir.TupleIndexExpr:
		fc.checkPlaceSubExprs(e)
		if p, ok := exprToPath(e); ok {
			if isDirectPlace(e) {
				fc.checkPathNotMoved(e, p)
			}
			bp := fc.makeBorrowPath(e, p)
			fc.checkAccessAgainstActiveBorrows([]borrowPath{bp}, nil, e.Span)
			if isConsume && isDirectPlace(e) && !fc.prog.IsCopy(e.Type) {
				fc.markMoved(e, p)
			}
		}

	case *hir.IndexExpr:
		fc.checkPlaceSubExprs(e)
		if p, ok := exprToPath(e); ok {
			if isDirectPlace(e) {
				fc.checkPathNotMoved(e, p)
			}
			bp := fc.makeBorrowPath(e, p)
			fc.checkAccessAgainstActiveBorrows([]borrowPath{bp}, nil, e.Span)
			if isConsume && isDirectPlace(e) && !fc.prog.IsCopy(e.Type) {
				fc.markMoved(e, p)
			}
		}

	case *hir.SliceRangeExpr:
		fc.checkExpr(e.Lo, false)
		fc.checkExpr(e.Hi, false)
		fc.checkPlaceSubExprs(e.Target)
		if p, ok := exprToPath(e); ok {
			if isDirectPlace(e.Target) {
				fc.checkPathNotMoved(e.Target, p)
			}
			bp := fc.makeBorrowPath(e, p)
			if e.Type != nil && e.Type.Mutable {
				fc.checkAccessAgainstActiveBorrows(nil, []borrowPath{bp}, e.Span)
			} else {
				fc.checkAccessAgainstActiveBorrows([]borrowPath{bp}, nil, e.Span)
			}
		}

	case *hir.UnaryExpr:
		switch e.Op {
		case hir.UnaryDeref:
			if ot := e.Operand.ExprType(); ot != nil && ot.Kind == hir.TypePtr && !fc.inUnsafe {
				fc.emit(span.Diagnostic{
					Code:     "E0308",
					Severity: span.SeverityError,
					Message:  "dereferencing a raw pointer requires an `unsafe` block",
					Labels:   []span.Label{{Span: e.Span, Message: "raw pointer dereference outside `unsafe`", Primary: true}},
				})
			}
			fc.checkExpr(e.Operand, false)

		case hir.UnaryAddrOf:
			fc.checkPlaceSubExprs(e.Operand)
			if p, ok := exprToPath(e.Operand); ok {
				if isDirectPlace(e.Operand) {
					fc.checkPathNotMoved(e.Operand, p)
				}
				bp := fc.makeBorrowPath(e.Operand, p)
				fc.checkAccessAgainstActiveBorrows([]borrowPath{bp}, nil, e.Span)
			}

		case hir.UnaryAddrOfMut:
			fc.checkPlaceSubExprs(e.Operand)
			if p, ok := exprToPath(e.Operand); ok {
				if isDirectPlace(e.Operand) {
					fc.checkPathNotMoved(e.Operand, p)
				}
				bp := fc.makeBorrowPath(e.Operand, p)
				fc.checkAccessAgainstActiveBorrows(nil, []borrowPath{bp}, e.Span)
			}

		default:
			fc.checkExpr(e.Operand, false)
		}

	case *hir.BinaryExpr:
		fc.checkExpr(e.Left, false)
		fc.checkExpr(e.Right, false)

	case *hir.CallExpr:
		fc.checkCall(e)

	case *hir.EnumCtorExpr:
		fc.checkEnumCtor(e)

	case *hir.BuiltinExpr:
		consume := e.Name == "own_new"
		for _, arg := range e.Args {
			fc.checkExpr(arg, consume)
		}

	case *hir.ConvertExpr:
		fc.checkExpr(e.Src, false)

	case *hir.VecOpExpr:
		fc.checkVecOpWithRecv(e, false, true)

	case *hir.CollOpExpr:
		fc.checkCollOpWithRecv(e, false, true)

	case *hir.StringOpExpr:
		fc.checkStringOpWithRecv(e, false, true)

	case *hir.EndianMemOpExpr:
		fc.checkEndianMemOpWithRecv(e, false, true)

	case *hir.MathOpExpr:
		for _, arg := range e.Args {
			fc.checkExpr(arg, false)
		}

	case *hir.OsOpExpr:
		// All `os.*` operations are safe and read-borrow their arguments.
		fc.checkParticipantCall("os", nil, hir.ModeRead, e.Args, e.ArgModes, false, false, false, "")
		if e.Diverges {
			fc.diverged = true
		}

	case *hir.CascadeExpr:
		fc.checkCascade(e, isConsume)

	case *hir.StructLitExpr:
		for _, f := range e.Fields {
			fc.checkExpr(f.Value, true)
		}

	case *hir.ArrayLitExpr:
		for _, el := range e.Elems {
			fc.checkExpr(el, true)
		}

	case *hir.TupleLitExpr:
		for _, el := range e.Elems {
			fc.checkExpr(el, true)
		}

	case *hir.BlockExpr:
		fc.checkBlockValue(e.Block, isConsume)

	case *hir.IfExpr:
		fc.checkIf(e, isConsume)

	case *hir.SwitchExpr:
		fc.checkSwitch(e, isConsume)

	case *hir.UnsafeExpr:
		prev := fc.inUnsafe
		fc.inUnsafe = true
		fc.checkBlockValue(e.Body, isConsume)
		fc.inUnsafe = prev

	case *hir.ScopeExpr:
		sf := &borrowFrame{}
		fc.borrowFrames = append(fc.borrowFrames, sf)
		fc.scopeFrames = append(fc.scopeFrames, sf)
		fc.scopeDepths = append(fc.scopeDepths, len(fc.scopes))
		fc.checkBlockWithTailHook(e.Body, isConsume, func(tail hir.Expr) {
			fc.checkNoScopedHandleEscape(tail, e.Span)
		})
		fc.scopeDepths = fc.scopeDepths[:len(fc.scopeDepths)-1]
		fc.scopeFrames = fc.scopeFrames[:len(fc.scopeFrames)-1]
		fc.borrowFrames = fc.borrowFrames[:len(fc.borrowFrames)-1]

	case *hir.SizeOfExpr, *hir.OffsetOfExpr:
		// Compile-time type/layout query; no runtime borrows or moves.

	case *hir.SliceFromRawExpr:
		if !fc.inUnsafe {
			fc.emit(span.Diagnostic{
				Code:     "E0308",
				Severity: span.SeverityError,
				Message:  "`slice_from_raw(...)` requires an `unsafe` block",
				Labels: []span.Label{
					{Span: e.Span, Message: "unsafe slice construction outside `unsafe`", Primary: true},
				},
			})
		}
		fc.checkExpr(e.Ptr, false)
		fc.checkExpr(e.Count, false)

	case *hir.ViewProjExpr:
		fc.checkExpr(e.Target, false)

	case *hir.ClosureExpr:
		if e.EnvStructName != "" && !e.Specialized {
			fc.emit(span.Diagnostic{
				Code:     "E0301",
				Severity: span.SeverityError,
				Message:  "capturing closure is second-class and can only be passed directly as a call argument",
				Labels:   []span.Label{{Span: e.Span, Message: "capturing closure cannot escape call argument position", Primary: true}},
			})
		}
		for _, capInfo := range e.Captures {
			if v := fc.lookupVar(capInfo.Name); v != nil {
				id := &hir.IdentExpr{Name: capInfo.Name, Type: capInfo.Type, Span: capInfo.Span}
				fc.checkPathNotMoved(id, AccessPath{Root: capInfo.Name})
			}
		}

	case *hir.AsmExpr:
		if !fc.inUnsafe {
			fc.emit(span.Diagnostic{
				Code:     "E0308",
				Severity: span.SeverityError,
				Message:  "inline assembly `asm(...)` requires an `unsafe` block",
				Labels:   []span.Label{{Span: e.Span, Message: "`asm(...)` outside `unsafe`", Primary: true}},
			})
		}
		for _, op := range e.Operands {
			fc.checkExpr(op.Expr, false)
		}
	}
}

type callParticipant struct {
	label  string
	span   span.Span
	reads  []borrowPath
	writes []borrowPath
	// byValue is set for an argument that the callee takes as a copy. A `mut self`
	// receiver may overlap such an argument, as in `s.push(s.last)`.
	byValue    bool
	isReceiver bool
}

// isScalarType reports whether a read-mode parameter of type t takes a copy.
func (fc *fnChecker) isScalarType(t *hir.Type) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case hir.TypeBool, hir.TypeInt, hir.TypeFloat, hir.TypeEndian, hir.TypePtr, hir.TypeBitStruct:
		return true
	case hir.TypeEnum:
		ed := fc.prog.Enums[t.Name]
		return ed != nil && !ed.HasPayloads
	}
	return false
}

func (fc *fnChecker) checkCall(e *hir.CallExpr) {
	fc.checkCallWithRecv(e, false, true)
}

func (fc *fnChecker) checkCallWithRecv(e *hir.CallExpr, skipRecvCheck, trackRecv bool) {
	if e.IsExtern && !fc.inUnsafe {
		fc.emit(span.Diagnostic{
			Code:     "E0308",
			Severity: span.SeverityError,
			Message:  fmt.Sprintf("calling `extern \"C\"` function `%s` requires an `unsafe` block", e.CalleeName),
			Labels:   []span.Label{{Span: e.Span, Message: "extern call outside `unsafe`", Primary: true}},
		})
	}

	if e.Callee != nil {
		fc.checkExpr(e.Callee, false)
	}
	if e.SpawnResult != nil {
		fc.checkSpawnArgs(e)
	}

	participants := make([]callParticipant, 0, len(e.Args)+1)

	if e.IsMethod && e.Receiver != nil && trackRecv {
		if !skipRecvCheck {
			fc.checkCallArgExpr(e.Receiver)
		} else if p, ok := exprToPath(e.Receiver); ok && isDirectPlace(e.Receiver) {
			fc.checkPathNotMoved(e.Receiver, p)
		}
		r, w := fc.extractCallAccess(e.Receiver, e.ReceiverMode, e.ReceiverViewProjected, e.ReceiverViewName)
		participants = append(participants, callParticipant{
			label:      "receiver",
			span:       e.Receiver.ExprSpan(),
			reads:      r,
			writes:     w,
			isReceiver: true,
		})
	}

	for i, arg := range e.Args {
		fc.checkCallArgExpr(arg)
		mode := hir.ModeRead
		if i < len(e.ArgModes) {
			mode = e.ArgModes[i]
		}
		isViewProj := i < len(e.IsViewProjection) && e.IsViewProjection[i]
		viewName := ""
		if i < len(e.ViewNames) {
			viewName = e.ViewNames[i]
		}
		r, w := fc.extractCallAccess(arg, mode, isViewProj, viewName)
		participants = append(participants, callParticipant{
			label:   fmt.Sprintf("argument %d", i+1),
			span:    arg.ExprSpan(),
			reads:   r,
			writes:  w,
			byValue: mode == hir.ModeRead && fc.isScalarType(arg.ExprType()),
		})
	}

	fc.checkCallPairConflicts(participants, e.CalleeName)
	for _, part := range participants {
		fc.checkAccessAgainstActiveBorrows(part.reads, part.writes, part.span)
	}
	if e.SpawnResult != nil && e.InScope && len(fc.scopeFrames) > 0 {
		sf := fc.scopeFrames[len(fc.scopeFrames)-1]
		var allReads, allWrites []borrowPath
		for _, part := range participants {
			allReads = append(allReads, part.reads...)
			allWrites = append(allWrites, part.writes...)
		}
		if len(allReads) > 0 || len(allWrites) > 0 {
			sf.borrows = append(sf.borrows, &activeBorrow{
				varID:      -1,
				name:       "spawn " + e.CalleeName,
				originSpan: e.Span,
				lastUse:    1 << 30,
				reads:      allReads,
				writes:     allWrites,
			})
		}
	}

	if e.IsMethod && e.Receiver != nil && trackRecv && e.ReceiverMode == hir.ModeMove && !fc.prog.IsCopy(e.Receiver.ExprType()) {
		if p, ok := exprToPath(e.Receiver); ok && isDirectPlace(e.Receiver) {
			fc.markMoved(e.Receiver, p)
		}
	}
	for i, arg := range e.Args {
		mode := hir.ModeRead
		if i < len(e.ArgModes) {
			mode = e.ArgModes[i]
		}
		if (mode == hir.ModeMove || isMoveExpr(arg)) && !fc.prog.IsCopy(arg.ExprType()) {
			if p, ok := exprToPath(arg); ok && isDirectPlace(arg) {
				fc.markMoved(arg, p)
			}
		}
	}
}

// checkSpawnArgs checks that the arguments of `spawn` are values of their own, which may go
// to another thread (or, inside `thread.scope`, safe borrows that outlive the scope).
func (fc *fnChecker) checkSpawnArgs(e *hir.CallExpr) {
	check := func(arg hir.Expr, mode hir.ParamMode) {
		t := arg.ExprType()
		var code, why string
		if e.InScope {
			code, why = fc.prog.SendProblemScoped(t)
		} else {
			code, why = fc.prog.SendProblem(t)
		}
		if code == "E0313" && fc.inUnsafe {
			code = ""
		}
		if !e.InScope {
			if code == "" && mode == hir.ModeMut {
				code, why = "E0311", "a thread cannot borrow with `mut`; pass the value with `move`"
			}
			if code == "" && mode == hir.ModeRead && !fc.prog.IsCopy(t) {
				code, why = "E0311", fmt.Sprintf("a thread cannot borrow `%s`; the parameter needs `move`", t.String())
			}
		}
		if code != "" {
			fc.emit(span.Diagnostic{
				Code:     code,
				Severity: span.SeverityError,
				Message:  why,
				Labels:   []span.Label{{Span: arg.ExprSpan(), Message: "goes to another thread", Primary: true}},
			})
		}
	}
	if e.IsMethod && e.Receiver != nil {
		check(e.Receiver, e.ReceiverMode)
	}
	for i, arg := range e.Args {
		mode := hir.ModeRead
		if i < len(e.ArgModes) {
			mode = e.ArgModes[i]
		}
		check(arg, mode)
	}
}

func isThreadHandleType(t *hir.Type) bool {
	if t == nil || t.Kind != hir.TypeStruct {
		return false
	}
	return t.Name == "thread__Handle" || strings.HasPrefix(t.Name, "thread__JoinHandle__")
}

func (fc *fnChecker) checkNoScopedHandleEscape(val hir.Expr, sp span.Span) {
	if val == nil || !isThreadHandleType(val.ExprType()) {
		return
	}
	if call, ok := val.(*hir.CallExpr); ok && call.InScope {
		fc.emit(span.Diagnostic{
			Code:     "E0310",
			Severity: span.SeverityError,
			Message:  "scoped thread handle cannot escape `thread.scope`",
			Labels:   []span.Label{{Span: sp, Message: "handle escapes `thread.scope`", Primary: true}},
		})
		return
	}
	if orig, tainted := fc.exprLocalEscapeOrigin(val); tainted {
		fc.emit(span.Diagnostic{
			Code:     "E0310",
			Severity: span.SeverityError,
			Message:  "scoped thread handle cannot escape `thread.scope`",
			Labels: []span.Label{
				{Span: sp, Message: "handle escapes `thread.scope`", Primary: true},
				{Span: orig, Message: "scoped thread spawned here"},
			},
		})
	}
}

func (fc *fnChecker) checkEnumCtor(e *hir.EnumCtorExpr) {
	callee := e.EnumName + "." + e.VariantName
	fc.checkParticipantCall(callee, nil, hir.ModeRead, e.Args, e.ArgModes, false, false, false, "")
}

func (fc *fnChecker) checkVecOpWithRecv(e *hir.VecOpExpr, skipRecvCheck, trackRecv bool) {
	fc.checkParticipantCall("vector op", e.Receiver, hir.ModeRead, e.Args, e.ArgModes, skipRecvCheck, trackRecv, false, "")
}

func (fc *fnChecker) checkCollOpWithRecv(e *hir.CollOpExpr, skipRecvCheck, trackRecv bool) {
	recvMode := hir.ModeRead
	var argModes []hir.ParamMode
	if len(e.ArgModes) > 0 {
		argModes = make([]hir.ParamMode, len(e.ArgModes))
		copy(argModes, e.ArgModes)
	}
	name := "collection op"

	switch e.Op {
	case hir.ListNew:
		name = "List.new"
	case hir.ListWithCap:
		name = "List.with_cap"
	case hir.ListPush:
		name = "List.push"
		recvMode = hir.ModeMut
		if len(e.Args) > 0 && len(argModes) == 0 {
			mode := hir.ModeRead
			if !fc.prog.IsCopy(e.Args[0].ExprType()) || isMoveExpr(e.Args[0]) {
				mode = hir.ModeMove
			}
			argModes = []hir.ParamMode{mode}
		}
	case hir.ListPop:
		name = "List.pop"
		recvMode = hir.ModeMut
	case hir.ListLen:
		name = "List.len"
	case hir.ListIsEmpty:
		name = "List.is_empty"
	case hir.ListClear:
		name = "List.clear"
		recvMode = hir.ModeMut
	case hir.ListAsSlice:
		name = "List.as_slice"
	case hir.MapNew:
		name = "Map.new"
	case hir.MapSet:
		name = "Map.set"
		recvMode = hir.ModeMut
		if len(e.Args) >= 2 && len(argModes) == 0 {
			km := hir.ModeRead
			if !fc.prog.IsCopy(e.Args[0].ExprType()) || isMoveExpr(e.Args[0]) {
				km = hir.ModeMove
			}
			vm := hir.ModeRead
			if !fc.prog.IsCopy(e.Args[1].ExprType()) || isMoveExpr(e.Args[1]) {
				vm = hir.ModeMove
			}
			argModes = []hir.ParamMode{km, vm}
		}
	case hir.MapGet:
		name = "Map.get"
		argModes = readOnlyModes(len(e.Args))
	case hir.MapHas:
		name = "Map.has"
		argModes = readOnlyModes(len(e.Args))
	case hir.MapRemove:
		name = "Map.remove"
		recvMode = hir.ModeMut
		argModes = readOnlyModes(len(e.Args))
	case hir.MapLen:
		name = "Map.len"
	case hir.MapClear:
		name = "Map.clear"
		recvMode = hir.ModeMut
	case hir.ValueClone:
		name = "clone"
	case hir.SliceCopyFrom:
		name = "copy_from"
		recvMode = hir.ModeMut
	case hir.SliceCopyWithin:
		name = "copy_within"
		recvMode = hir.ModeMut
	case hir.SliceSplitAt:
		name = "split_at"
	case hir.SliceSplitAtMut:
		name = "split_at_mut"
		recvMode = hir.ModeMut
	case hir.SliceSwapAt:
		name = "swap_at"
		recvMode = hir.ModeMut
	case hir.SliceAsEndian:
		name = "as_endian"
		if e.Type != nil && e.Type.Mutable {
			recvMode = hir.ModeMut
		}
	}

	fc.checkParticipantCall(name, e.Receiver, recvMode, e.Args, argModes, skipRecvCheck, trackRecv, false, "")
}

func (fc *fnChecker) checkStringOpWithRecv(e *hir.StringOpExpr, skipRecvCheck, trackRecv bool) {
	recvMode := hir.ModeRead
	name := "String op"
	switch e.Op {
	case hir.StrNew:
		name = "String.new"
	case hir.StrFrom:
		name = "String.from"
	case hir.StrToString:
		name = "Str.to_string"
	case hir.StrFromSlice:
		name = "String.from_slice"
	case hir.StrClone:
		name = "String.clone"
	case hir.StrPushByte:
		name = "String.push_byte"
		recvMode = hir.ModeMut
	case hir.StrPushStr:
		name = "String.push_str"
		recvMode = hir.ModeMut
	case hir.StrPushString:
		name = "String.push_string"
		recvMode = hir.ModeMut
	case hir.StrPushU64:
		name = "String.push_u64"
		recvMode = hir.ModeMut
	case hir.StrPushI64:
		name = "String.push_i64"
		recvMode = hir.ModeMut
	case hir.StrPushHex:
		name = "String.push_hex"
		recvMode = hir.ModeMut
	case hir.StrLen:
		name = "String.len"
	case hir.StrIsEmpty:
		name = "String.is_empty"
	case hir.StrByteAt:
		name = "String.byte_at"
	case hir.StrAsBytes:
		name = "String.as_bytes"
	case hir.StrCStr:
		name = "String.cstr"
	case hir.StrEq:
		name = "String.eq"
	case hir.StrEqStr:
		name = "String.eq_str"
	case hir.StrClear:
		name = "String.clear"
		recvMode = hir.ModeMut
	}
	fc.checkParticipantCall(name, e.Receiver, recvMode, e.Args, readOnlyModes(len(e.Args)), skipRecvCheck, trackRecv, false, "")
}

func (fc *fnChecker) checkEndianMemOpWithRecv(e *hir.EndianMemOpExpr, skipRecvCheck, trackRecv bool) {
	recvMode := hir.ModeRead
	name := "endian read"
	switch e.Op {
	case hir.MemWriteU16LE, hir.MemWriteU32LE, hir.MemWriteU16BE, hir.MemWriteU32BE:
		recvMode = hir.ModeMut
		name = "endian write"
	}
	fc.checkParticipantCall(name, e.Receiver, recvMode, e.Args, readOnlyModes(len(e.Args)), skipRecvCheck, trackRecv, false, "")
}

func readOnlyModes(n int) []hir.ParamMode {
	if n <= 0 {
		return nil
	}
	return make([]hir.ParamMode, n) // zero value is hir.ModeRead
}

func (fc *fnChecker) checkParticipantCall(
	callee string,
	recv hir.Expr,
	recvMode hir.ParamMode,
	args []hir.Expr,
	argModes []hir.ParamMode,
	skipRecvCheck bool,
	trackRecv bool,
	recvViewProj bool,
	recvViewName string,
) {
	participants := make([]callParticipant, 0, len(args)+1)

	if recv != nil && trackRecv {
		if !skipRecvCheck {
			fc.checkCallArgExpr(recv)
		} else if p, ok := exprToPath(recv); ok && isDirectPlace(recv) {
			fc.checkPathNotMoved(recv, p)
		}
		r, w := fc.extractCallAccess(recv, recvMode, recvViewProj, recvViewName)
		participants = append(participants, callParticipant{
			label:      "receiver",
			span:       recv.ExprSpan(),
			reads:      r,
			writes:     w,
			isReceiver: true,
		})
	}

	for i, arg := range args {
		fc.checkCallArgExpr(arg)
		mode := hir.ModeRead
		if i < len(argModes) {
			mode = argModes[i]
		}
		r, w := fc.extractCallAccess(arg, mode, false, "")
		participants = append(participants, callParticipant{
			label:   fmt.Sprintf("argument %d", i+1),
			span:    arg.ExprSpan(),
			reads:   r,
			writes:  w,
			byValue: mode == hir.ModeRead && fc.isScalarType(arg.ExprType()),
		})
	}

	fc.checkCallPairConflicts(participants, callee)
	for _, part := range participants {
		fc.checkAccessAgainstActiveBorrows(part.reads, part.writes, part.span)
	}

	if recv != nil && trackRecv && recvMode == hir.ModeMove && !fc.prog.IsCopy(recv.ExprType()) {
		if p, ok := exprToPath(recv); ok && isDirectPlace(recv) {
			fc.markMoved(recv, p)
		}
	}
	for i, arg := range args {
		mode := hir.ModeRead
		if i < len(argModes) {
			mode = argModes[i]
		}
		if (mode == hir.ModeMove || isMoveExpr(arg)) && !fc.prog.IsCopy(arg.ExprType()) {
			if p, ok := exprToPath(arg); ok && isDirectPlace(arg) {
				fc.markMoved(arg, p)
			}
		}
	}
}

func (fc *fnChecker) checkCascade(e *hir.CascadeExpr, isConsume bool) {
	// Check Target once (including `unsafe` for `gb->ram`, moved check for InPlace,
	// and move if an RValue target is consumed).
	fc.checkExpr(e.Target, !e.InPlace && isConsume)

	for _, step := range e.Steps {
		switch step.Kind {
		case hir.CascadeFieldAssign:
			fc.checkExpr(step.Value, true)
			if e.InPlace && step.Field != nil {
				if p, ok := exprToPath(step.Field); ok {
					if isDirectPlace(step.Field) {
						fc.checkPathNotMoved(step.Field, p)
					}
					bp := fc.makeBorrowPath(step.Field, p)
					fc.checkAccessAgainstActiveBorrows(nil, []borrowPath{bp}, step.Span)
					if step.Op == hir.AssignEq && isDirectPlace(step.Field) {
						fc.clearMovedSubpath(step.Field, p)
					}
				}
			}

		case hir.CascadeIndexAssign:
			if step.Index != nil {
				fc.checkExpr(step.Index.Index, false)
			}
			fc.checkExpr(step.Value, true)
			if e.InPlace && step.Index != nil {
				if p, ok := exprToPath(step.Index); ok {
					if isDirectPlace(step.Index) {
						fc.checkPathNotMoved(step.Index, p)
					}
					bp := fc.makeBorrowPath(step.Index, p)
					fc.checkAccessAgainstActiveBorrows(nil, []borrowPath{bp}, step.Span)
					if step.Op == hir.AssignEq && isDirectPlace(step.Index) {
						fc.clearMovedSubpath(step.Index, p)
					}
				}
			}

		case hir.CascadeCall:
			if step.Call == nil {
				continue
			}
			switch call := step.Call.(type) {
			case *hir.CallExpr:
				fc.checkCallWithRecv(call, true, e.InPlace)
			case *hir.VecOpExpr:
				fc.checkVecOpWithRecv(call, true, e.InPlace)
			case *hir.CollOpExpr:
				fc.checkCollOpWithRecv(call, true, e.InPlace)
			case *hir.StringOpExpr:
				fc.checkStringOpWithRecv(call, true, e.InPlace)
			case *hir.EndianMemOpExpr:
				fc.checkEndianMemOpWithRecv(call, true, e.InPlace)
			case *hir.BuiltinExpr:
				for i, arg := range call.Args {
					if i == 0 && arg == e.Target {
						continue
					}
					fc.checkExpr(arg, false)
				}
			case *hir.MathOpExpr:
				for i, arg := range call.Args {
					if i == 0 && arg == e.Target {
						continue
					}
					fc.checkExpr(arg, false)
				}
			case *hir.ConvertExpr:
				if call.Src != e.Target {
					fc.checkExpr(call.Src, false)
				}
			case *hir.OsOpExpr:
				for i, arg := range call.Args {
					if i == 0 && arg == e.Target {
						continue
					}
					fc.checkExpr(arg, false)
				}
				if call.Diverges {
					fc.diverged = true
				}
			default:
				fc.checkExpr(call, false)
			}
		}
	}
}

func (fc *fnChecker) checkCallArgExpr(e hir.Expr) {
	if e == nil {
		return
	}
	switch a := e.(type) {
	case *hir.MoveExpr:
		fc.checkCallArgExpr(a.Value)
		return
	case *hir.UnaryExpr:
		switch a.Op {
		case hir.UnaryAddrOf, hir.UnaryAddrOfMut:
			fc.checkPlaceSubExprs(a.Operand)
			if p, ok := exprToPath(a.Operand); ok && isDirectPlace(a.Operand) {
				fc.checkPathNotMoved(a.Operand, p)
			}
			return
		case hir.UnaryDeref:
			fc.checkPlaceSubExprs(a)
			return
		default:
			fc.checkExpr(a, false)
			return
		}
	case *hir.IdentExpr:
		if a.IsConst {
			return
		}
		if p, ok := exprToPath(a); ok {
			fc.checkPathNotMoved(a, p)
		}
		return
	case *hir.FieldExpr, *hir.TupleIndexExpr, *hir.IndexExpr, *hir.PtrFieldExpr, *hir.NarrowMemberExpr, *hir.UnionSubsetExpr:
		fc.checkPlaceSubExprs(a)
		if p, ok := exprToPath(a); ok && isDirectPlace(a) {
			fc.checkPathNotMoved(a, p)
		}
		return
	case *hir.SliceRangeExpr:
		fc.checkExpr(a.Lo, false)
		fc.checkExpr(a.Hi, false)
		fc.checkPlaceSubExprs(a.Target)
		if p, ok := exprToPath(a); ok && isDirectPlace(a.Target) {
			fc.checkPathNotMoved(a.Target, p)
		}
		return
	default:
		fc.checkExpr(e, false)
	}
}

func (fc *fnChecker) extractCallAccess(e hir.Expr, mode hir.ParamMode, isViewProj bool, viewName string) (reads []borrowPath, writes []borrowPath) {
	if e == nil {
		return nil, nil
	}
	if isViewProj && viewName != "" {
		base, ok := exprToPath(e)
		if !ok {
			return nil, nil
		}
		rootID := fc.pathRootVarID(e)
		r, w := ExpandViewPaths(fc.prog, base, viewName)
		if mode == hir.ModeRead {
			r, w = downgradeWritesToReads(r, w)
		}
		for _, p := range r {
			reads = append(reads, borrowPath{rootVarID: rootID, path: p, viewName: viewName})
		}
		for _, p := range w {
			writes = append(writes, borrowPath{rootVarID: rootID, path: p, viewName: viewName})
		}
		return reads, writes
	}

	switch a := e.(type) {
	case *hir.ClosureExpr:
		for _, capInfo := range a.Captures {
			if v := fc.lookupVar(capInfo.Name); v != nil {
				bp := borrowPath{rootVarID: v.id, path: AccessPath{Root: capInfo.Name}}
				if capInfo.IsMut {
					writes = append(writes, bp)
				} else {
					reads = append(reads, bp)
				}
			}
		}
		return reads, writes
	case *hir.UnaryExpr:
		switch a.Op {
		case hir.UnaryAddrOf:
			if p, ok := exprToPath(a.Operand); ok {
				return []borrowPath{fc.makeBorrowPath(a.Operand, p)}, nil
			}
			return nil, nil
		case hir.UnaryAddrOfMut:
			if p, ok := exprToPath(a.Operand); ok {
				return nil, []borrowPath{fc.makeBorrowPath(a.Operand, p)}
			}
			return nil, nil
		case hir.UnaryDeref:
			if p, ok := exprToPath(a); ok {
				bp := fc.makeBorrowPath(a, p)
				if mode == hir.ModeMut || mode == hir.ModeMove {
					return nil, []borrowPath{bp}
				}
				return []borrowPath{bp}, nil
			}
			return nil, nil
		default:
			return nil, nil
		}

	case *hir.SliceRangeExpr:
		p, ok := exprToPath(a)
		if !ok {
			return nil, nil
		}
		bp := fc.makeBorrowPath(a, p)
		if (a.Type != nil && a.Type.Mutable) || mode == hir.ModeMut || mode == hir.ModeMove {
			return nil, []borrowPath{bp}
		}
		return []borrowPath{bp}, nil

	default:
		p, ok := exprToPath(e)
		if !ok {
			return nil, nil
		}
		bp := fc.makeBorrowPath(e, p)
		if mode == hir.ModeMut || mode == hir.ModeMove || isMoveExpr(e) {
			return nil, []borrowPath{bp}
		}
		return []borrowPath{bp}, nil
	}
}

// readsBeside returns the reads of p that conflict with the writes of writer.
func (p callParticipant) readsBeside(writer callParticipant) []borrowPath {
	if p.byValue && writer.isReceiver {
		return nil
	}
	return p.reads
}

func (fc *fnChecker) checkCallPairConflicts(parts []callParticipant, callee string) {
	for i := 0; i < len(parts); i++ {
		for j := i + 1; j < len(parts); j++ {
			a, b := parts[i], parts[j]
			if w, other, conflict := findConflict(a.writes, b.readsBeside(a), b.writes); conflict {
				fc.emitConflict(callee, a, b, w, other)
				continue
			}
			if w, other, conflict := findConflict(b.writes, a.readsBeside(b), a.writes); conflict {
				fc.emitConflict(callee, b, a, w, other)
			}
		}
	}
}

func findConflict(writes, otherReads, otherWrites []borrowPath) (borrowPath, borrowPath, bool) {
	for _, w := range writes {
		for _, ow := range otherWrites {
			if borrowPathsOverlap(w, ow) {
				return w, ow, true
			}
		}
		for _, or := range otherReads {
			if borrowPathsOverlap(w, or) {
				return w, or, true
			}
		}
	}
	return borrowPath{}, borrowPath{}, false
}

func (fc *fnChecker) emitConflict(callee string, writer, other callParticipant, w, o borrowPath) {
	wDesc := fmt.Sprintf("`%s`", w.path.String())
	if w.viewName != "" {
		wDesc = fmt.Sprintf("`%s` (via view `%s`)", w.path.String(), w.viewName)
	}
	oDesc := fmt.Sprintf("`%s`", o.path.String())
	if o.viewName != "" {
		oDesc = fmt.Sprintf("`%s` (via view `%s`)", o.path.String(), o.viewName)
	}
	fc.emit(span.Diagnostic{
		Code:     "E0302",
		Severity: span.SeverityError,
		Message:  fmt.Sprintf("conflicting borrow in call to `%s`: %s overlaps with %s", callee, wDesc, oDesc),
		Labels: []span.Label{
			{Span: other.span, Message: fmt.Sprintf("%s borrows %s", other.label, oDesc), Primary: true},
			{Span: writer.span, Message: fmt.Sprintf("%s mutably borrows %s", writer.label, wDesc)},
		},
	})
}

func (fc *fnChecker) checkAccessAgainstActiveBorrows(reads, writes []borrowPath, sp span.Span) {
	for _, frame := range fc.borrowFrames {
		for _, b := range frame.borrows {
			for _, w := range writes {
				for _, bw := range b.writes {
					if borrowPathsOverlap(w, bw) {
						fc.emit(span.Diagnostic{
							Code:     "E0302",
							Severity: span.SeverityError,
							Message:  fmt.Sprintf("cannot mutably borrow `%s` while mutable borrow `%s` (`%s`) is still active", w.path.String(), b.name, bw.path.String()),
							Labels: []span.Label{
								{Span: sp, Message: fmt.Sprintf("conflicting mutable access to `%s`", w.path.String()), Primary: true},
								{Span: b.originSpan, Message: fmt.Sprintf("active mutable borrow `%s` created here", b.name)},
							},
						})
						goto nextBorrow
					}
				}
				for _, br := range b.reads {
					if borrowPathsOverlap(w, br) {
						fc.emit(span.Diagnostic{
							Code:     "E0302",
							Severity: span.SeverityError,
							Message:  fmt.Sprintf("cannot mutably borrow `%s` while immutable borrow `%s` (`%s`) is still active", w.path.String(), b.name, br.path.String()),
							Labels: []span.Label{
								{Span: sp, Message: fmt.Sprintf("conflicting mutable access to `%s`", w.path.String()), Primary: true},
								{Span: b.originSpan, Message: fmt.Sprintf("active immutable borrow `%s` created here", b.name)},
							},
						})
						goto nextBorrow
					}
				}
			}
			for _, r := range reads {
				for _, bw := range b.writes {
					if borrowPathsOverlap(r, bw) {
						fc.emit(span.Diagnostic{
							Code:     "E0302",
							Severity: span.SeverityError,
							Message:  fmt.Sprintf("cannot read `%s` while mutable borrow `%s` (`%s`) is still active", r.path.String(), b.name, bw.path.String()),
							Labels: []span.Label{
								{Span: sp, Message: fmt.Sprintf("conflicting read of `%s`", r.path.String()), Primary: true},
								{Span: b.originSpan, Message: fmt.Sprintf("active mutable borrow `%s` created here", b.name)},
							},
						})
						goto nextBorrow
					}
				}
			}
		nextBorrow:
		}
	}
}

func (fc *fnChecker) checkIf(e *hir.IfExpr, isConsume bool) {
	fc.checkExpr(e.Cond, false)
	afterCond := fc.snapshot()

	fc.diverged = false
	fc.checkBlockValue(e.Then, isConsume)
	thenDiv := fc.diverged
	thenState := fc.snapshot()

	if e.Else == nil {
		if thenDiv {
			fc.restore(afterCond)
		} else {
			fc.restore(mergeStates([]flowState{afterCond, thenState}))
		}
		fc.diverged = false
		return
	}

	fc.restore(afterCond)
	fc.diverged = false
	fc.checkElse(e.Else, isConsume)
	elseDiv := fc.diverged
	elseState := fc.snapshot()

	fc.mergeBranches(thenDiv, thenState, elseDiv, elseState)
}

func (fc *fnChecker) checkElse(el hir.Expr, isConsume bool) {
	switch x := el.(type) {
	case *hir.BlockExpr:
		fc.checkBlockValue(x.Block, isConsume)
	case *hir.IfExpr:
		fc.checkIf(x, isConsume)
	default:
		fc.checkExpr(el, isConsume)
	}
}

func (fc *fnChecker) mergeBranches(thenDiv bool, thenState flowState, elseDiv bool, elseState flowState) {
	switch {
	case thenDiv && elseDiv:
		fc.diverged = true
	case thenDiv:
		fc.restore(elseState)
		fc.diverged = false
	case elseDiv:
		fc.restore(thenState)
		fc.diverged = false
	default:
		fc.restore(mergeStates([]flowState{thenState, elseState}))
		fc.diverged = false
	}
}

func (fc *fnChecker) checkSwitch(e *hir.SwitchExpr, isConsume bool) {
	if !e.Tagless && e.Scrutinee != nil {
		// Switching on a place is a read-only borrow, never a move.
		fc.checkExpr(e.Scrutinee, false)
	}
	base := fc.snapshot()

	hasCatchAll := e.PatPlan != nil || e.Exhaustive
	coveredVariants := make(map[string]bool)
	var liveStates []flowState
	curState := base

	for _, arm := range e.Arms {
		if arm == nil {
			continue
		}
		if arm.IsDefault {
			hasCatchAll = true
		}
		var armBindings []hir.SwitchBinding
		armTypeBinding := make(map[string]bool)
		seenBind := make(map[string]bool)
		for _, item := range arm.Items {
			if item.Kind == hir.ArmWildcard {
				hasCatchAll = true
			} else if item.Kind == hir.ArmEnum && item.EnumVariant != "" {
				coveredVariants[item.EnumVariant] = true
			}
			if e.Tagless && item.Cond != nil {
				fc.restore(curState)
				fc.diverged = false
				fc.checkExpr(item.Cond, false)
				curState = fc.snapshot()
			}
			for _, b := range item.Bindings {
				if b.Name != "" && b.Name != "_" && !seenBind[b.Name] {
					seenBind[b.Name] = true
					armBindings = append(armBindings, b)
					if item.Kind == hir.ArmType {
						armTypeBinding[b.Name] = true
					}
				}
			}
		}

		if e.Tagless {
			fc.restore(curState)
		} else {
			fc.restore(base)
		}
		fc.diverged = false
		fc.pushScope()
		for _, b := range armBindings {
			ownsDrop := armTypeBinding[b.Name] && fc.prog.NeedsDrop(b.Type) && (isMoveExpr(e.Scrutinee) || !isDirectPlace(e.Scrutinee))
			fc.defineVar(b.Name, b.Type, b.Span, ownsDrop, false, false, hir.ModeRead)
		}
		fc.checkBlockValue(arm.Body, isConsume)
		armDiv := fc.diverged
		armState := fc.snapshot()
		fc.popScope()

		if !armDiv {
			liveStates = append(liveStates, armState)
		}
	}

	if !hasCatchAll && !e.Tagless && e.Scrutinee != nil {
		if st := e.Scrutinee.ExprType(); st != nil {
			switch st.Kind {
			case hir.TypeEnum:
				if ed := fc.prog.Enums[st.Name]; ed != nil && len(ed.Variants) > 0 {
					allCovered := true
					for _, v := range ed.Variants {
						if !coveredVariants[v.Name] {
							allCovered = false
							break
						}
					}
					if allCovered {
						hasCatchAll = true
					}
				}
			}
		}
	}

	if e.Diverges || (len(liveStates) == 0 && len(e.Arms) > 0 && hasCatchAll) {
		fc.diverged = true
		return
	}
	if !hasCatchAll {
		if e.Tagless {
			liveStates = append(liveStates, curState)
		} else {
			liveStates = append(liveStates, base)
		}
	}
	fc.restore(mergeStates(liveStates))
	fc.diverged = false
}

// --- Place Helpers & Ownership Tracking ---

func (fc *fnChecker) checkPlaceSubExprs(expr hir.Expr) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *hir.IdentExpr:
		return

	case *hir.MoveExpr:
		fc.checkPlaceSubExprs(e.Value)

	case *hir.NarrowMemberExpr:
		fc.checkPlaceSubExprs(e.Base)

	case *hir.UnionSubsetExpr:
		fc.checkPlaceSubExprs(e.Base)

	case *hir.TypeTestExpr:
		fc.checkExpr(e.Value, false)

	case *hir.FieldExpr:
		fc.checkPlaceSubExprs(e.Target)

	case *hir.TupleIndexExpr:
		fc.checkPlaceSubExprs(e.Target)

	case *hir.PtrFieldExpr:
		if !fc.inUnsafe {
			fc.emit(span.Diagnostic{
				Code:     "E0308",
				Severity: span.SeverityError,
				Message:  "accessing a field through a raw pointer requires an `unsafe` block",
				Labels:   []span.Label{{Span: e.Span, Message: "raw pointer field access outside `unsafe`", Primary: true}},
			})
		}
		fc.checkExpr(e.Ptr, false)

	case *hir.IndexExpr:
		if tt := e.Target.ExprType(); tt != nil && tt.Kind == hir.TypePtr && !fc.inUnsafe {
			fc.emit(span.Diagnostic{
				Code:     "E0308",
				Severity: span.SeverityError,
				Message:  "indexing a raw pointer requires an `unsafe` block",
				Labels:   []span.Label{{Span: e.Span, Message: "raw pointer indexing outside `unsafe`", Primary: true}},
			})
		}
		fc.checkExpr(e.Index, false)
		fc.checkPlaceSubExprs(e.Target)

	case *hir.SliceRangeExpr:
		fc.checkExpr(e.Lo, false)
		fc.checkExpr(e.Hi, false)
		fc.checkPlaceSubExprs(e.Target)

	case *hir.UnaryExpr:
		if e.Op == hir.UnaryDeref {
			if ot := e.Operand.ExprType(); ot != nil && ot.Kind == hir.TypePtr && !fc.inUnsafe {
				fc.emit(span.Diagnostic{
					Code:     "E0308",
					Severity: span.SeverityError,
					Message:  "dereferencing a raw pointer requires an `unsafe` block",
					Labels:   []span.Label{{Span: e.Span, Message: "raw pointer dereference outside `unsafe`", Primary: true}},
				})
			}
			fc.checkExpr(e.Operand, false)
			return
		}
		fc.checkPlaceSubExprs(e.Operand)

	default:
		fc.checkExpr(expr, false)
	}
}

func (fc *fnChecker) pathRootVarID(expr hir.Expr) int {
	name, ok := rootIdentName(expr)
	if !ok {
		return -1
	}
	v := fc.lookupVar(name)
	if v == nil {
		return -1
	}
	return v.id
}

func (fc *fnChecker) makeBorrowPath(expr hir.Expr, p AccessPath) borrowPath {
	return borrowPath{
		rootVarID: fc.pathRootVarID(expr),
		path:      p,
	}
}

func (fc *fnChecker) checkPathNotMoved(expr hir.Expr, p AccessPath) {
	name, ok := rootIdentName(expr)
	if !ok {
		return
	}
	v := fc.lookupVar(name)
	if v == nil {
		return
	}
	vm, exists := fc.moves[v.id]
	if !exists {
		return
	}
	if vm.maybeMoved {
		labels := []span.Label{
			{Span: expr.ExprSpan(), Message: fmt.Sprintf("use of moved value `%s`", p.String()), Primary: true},
		}
		if vm.movedAt != (span.Span{}) {
			labels = append(labels, span.Label{Span: vm.movedAt, Message: "value moved here"})
		}
		fc.emit(span.Diagnostic{
			Code:     "E0305",
			Severity: span.SeverityError,
			Message:  fmt.Sprintf("use of moved value `%s`", p.String()),
			Labels:   labels,
			Help:     fc.moveHelp(vm.movedAt),
		})
		return
	}
	for _, mp := range vm.movedPaths {
		if Overlaps(p, mp.path) {
			labels := []span.Label{
				{Span: expr.ExprSpan(), Message: fmt.Sprintf("use of moved value `%s`", p.String()), Primary: true},
			}
			if mp.span != (span.Span{}) {
				labels = append(labels, span.Label{Span: mp.span, Message: fmt.Sprintf("`%s` moved here", mp.path.String())})
			}
			fc.emit(span.Diagnostic{
				Code:     "E0305",
				Severity: span.SeverityError,
				Message:  fmt.Sprintf("use of moved value `%s`", p.String()),
				Labels:   labels,
				Help:     fc.moveHelp(mp.span),
			})
			return
		}
	}
}

// checkParentPathNotMoved verifies that neither the whole root variable nor any
// strict parent prefix of p has been moved (allowing plain `=` to refill p itself).
func (fc *fnChecker) checkParentPathNotMoved(expr hir.Expr, p AccessPath) {
	name, ok := rootIdentName(expr)
	if !ok {
		return
	}
	v := fc.lookupVar(name)
	if v == nil {
		return
	}
	vm, exists := fc.moves[v.id]
	if !exists {
		return
	}
	if vm.maybeMoved {
		labels := []span.Label{
			{Span: expr.ExprSpan(), Message: fmt.Sprintf("use of moved value `%s`", p.String()), Primary: true},
		}
		if vm.movedAt != (span.Span{}) {
			labels = append(labels, span.Label{Span: vm.movedAt, Message: "value moved here"})
		}
		fc.emit(span.Diagnostic{
			Code:     "E0305",
			Severity: span.SeverityError,
			Message:  fmt.Sprintf("use of moved value `%s`", p.String()),
			Labels:   labels,
			Help:     fc.moveHelp(vm.movedAt),
		})
		return
	}
	for _, mp := range vm.movedPaths {
		if len(mp.path.Fields) < len(p.Fields) && isPrefixPath(mp.path, p) {
			labels := []span.Label{
				{Span: expr.ExprSpan(), Message: fmt.Sprintf("use of moved value `%s`", p.String()), Primary: true},
			}
			if mp.span != (span.Span{}) {
				labels = append(labels, span.Label{Span: mp.span, Message: fmt.Sprintf("`%s` moved here", mp.path.String())})
			}
			fc.emit(span.Diagnostic{
				Code:     "E0305",
				Severity: span.SeverityError,
				Message:  fmt.Sprintf("use of moved value `%s`", p.String()),
				Labels:   labels,
				Help:     fc.moveHelp(mp.span),
			})
			return
		}
	}
}

func (fc *fnChecker) isPathMoved(expr hir.Expr, p AccessPath) bool {
	name, ok := rootIdentName(expr)
	if !ok {
		return false
	}
	v := fc.lookupVar(name)
	if v == nil {
		return false
	}
	vm, exists := fc.moves[v.id]
	if !exists {
		return false
	}
	if vm.defMoved {
		return true
	}
	for _, mp := range vm.movedPaths {
		if isPrefixPath(mp.path, p) {
			return true
		}
	}
	return false
}

// moveHelp names `.clone` where the value that moved could be copied instead.
func (fc *fnChecker) moveHelp(movedAt span.Span) string {
	if fc.clonableMoves[movedAt] {
		return "write `.clone` where it moves to copy the value instead"
	}
	return ""
}

func (fc *fnChecker) markMoved(expr hir.Expr, p AccessPath) {
	name, ok := rootIdentName(expr)
	if !ok {
		return
	}
	v := fc.lookupVar(name)
	if v == nil {
		return
	}
	if t := expr.ExprType(); t != nil && (t.Kind == hir.TypeArray || t.Kind == hir.TypeStruct) && t.IsPlainData(fc.prog) {
		if fc.clonableMoves == nil {
			fc.clonableMoves = make(map[span.Span]bool)
		}
		fc.clonableMoves[expr.ExprSpan()] = true
	}
	vm := fc.moves[v.id]
	if len(p.Fields) == 0 {
		vm.maybeMoved = true
		vm.defMoved = true
		vm.movedAt = expr.ExprSpan()
		vm.movedPaths = nil
	} else {
		vm.movedPaths = append(vm.movedPaths, movedPath{path: p, span: expr.ExprSpan()})
	}
	fc.moves[v.id] = vm
}

func (fc *fnChecker) clearMovedSubpath(expr hir.Expr, p AccessPath) {
	name, ok := rootIdentName(expr)
	if !ok {
		return
	}
	v := fc.lookupVar(name)
	if v == nil {
		return
	}
	vm, exists := fc.moves[v.id]
	if !exists || vm.maybeMoved || len(vm.movedPaths) == 0 {
		return
	}
	var kept []movedPath
	for _, mp := range vm.movedPaths {
		if !isPrefixPath(p, mp.path) {
			kept = append(kept, mp)
		}
	}
	vm.movedPaths = kept
	if !vm.maybeMoved && !vm.defMoved && len(vm.movedPaths) == 0 {
		delete(fc.moves, v.id)
	} else {
		fc.moves[v.id] = vm
	}
}

func isPrefixPath(prefix, target AccessPath) bool {
	if prefix.Root != target.Root || len(prefix.Fields) > len(target.Fields) {
		return false
	}
	for i := range prefix.Fields {
		if prefix.Fields[i] != target.Fields[i] {
			return false
		}
	}
	return true
}

// --- Local Borrow Tracking & `become` Escape Helpers ---

type tupleElemBorrow struct {
	reads  []borrowPath
	writes []borrowPath
}

func (fc *fnChecker) extractTupleElementBorrows(init hir.Expr, n int) []tupleElemBorrow {
	out := make([]tupleElemBorrow, n)
	if init == nil || n == 0 {
		return out
	}
	if tl, ok := init.(*hir.TupleLitExpr); ok {
		for i := 0; i < n && i < len(tl.Elems); i++ {
			r, w, ok := fc.extractLocalBorrow(tl.Elems[i])
			if ok {
				out[i] = tupleElemBorrow{reads: r, writes: w}
			}
		}
		return out
	}
	// `split_at_mut` produces two disjoint mutable slices backed by `Receiver`.
	// Give them distinct synthetic sub-paths (`#split0`, `#split1`) under the
	// receiver path so both overlap the receiver while remaining disjoint from each other.
	if co, ok := init.(*hir.CollOpExpr); ok && (co.Op == hir.SliceSplitAtMut || co.Op == hir.SliceSplitAt) && co.Receiver != nil {
		if p, pok := exprToPath(co.Receiver); pok {
			rootID := fc.pathRootVarID(co.Receiver)
			for i := 0; i < n && i < 2; i++ {
				sp := borrowPath{rootVarID: rootID, path: p.Field(fmt.Sprintf("#split%d", i))}
				if co.Op == hir.SliceSplitAtMut {
					out[i] = tupleElemBorrow{writes: []borrowPath{sp}}
				} else {
					out[i] = tupleElemBorrow{reads: []borrowPath{sp}}
				}
			}
			return out
		}
	}
	if r, w, ok := fc.extractLocalBorrow(init); ok {
		for i := 0; i < n; i++ {
			out[i] = tupleElemBorrow{reads: r, writes: w}
		}
	}
	return out
}

func (fc *fnChecker) extractLocalBorrow(init hir.Expr) (reads []borrowPath, writes []borrowPath, ok bool) {
	if init == nil {
		return nil, nil, false
	}
	switch e := init.(type) {
	case *hir.ViewProjExpr:
		if p, pok := exprToPath(e.Target); pok {
			rootID := fc.pathRootVarID(e.Target)
			r, w := ExpandViewPaths(fc.prog, p, e.ViewName)
			var br, bw []borrowPath
			for _, rp := range r {
				br = append(br, borrowPath{rootVarID: rootID, path: rp, viewName: e.ViewName})
			}
			for _, wp := range w {
				bw = append(bw, borrowPath{rootVarID: rootID, path: wp, viewName: e.ViewName})
			}
			return br, bw, true
		}
	case *hir.UnaryExpr:
		switch e.Op {
		case hir.UnaryAddrOf:
			if p, pok := exprToPath(e.Operand); pok {
				return []borrowPath{fc.makeBorrowPath(e.Operand, p)}, nil, true
			}
		case hir.UnaryAddrOfMut:
			if p, pok := exprToPath(e.Operand); pok {
				return nil, []borrowPath{fc.makeBorrowPath(e.Operand, p)}, true
			}
		}
	case *hir.SliceRangeExpr:
		if p, pok := exprToPath(e); pok {
			bp := fc.makeBorrowPath(e, p)
			if e.Type != nil && e.Type.Mutable {
				return nil, []borrowPath{bp}, true
			}
			return []borrowPath{bp}, nil, true
		}
	case *hir.CollOpExpr:
		switch e.Op {
		case hir.ListAsSlice, hir.SliceSplitAt:
			if e.Receiver != nil {
				if p, pok := exprToPath(e.Receiver); pok {
					return []borrowPath{fc.makeBorrowPath(e.Receiver, p)}, nil, true
				}
			}
		case hir.SliceSplitAtMut:
			if e.Receiver != nil {
				if p, pok := exprToPath(e.Receiver); pok {
					return nil, []borrowPath{fc.makeBorrowPath(e.Receiver, p)}, true
				}
			}
		case hir.SliceAsEndian:
			if e.Receiver != nil {
				if p, pok := exprToPath(e.Receiver); pok {
					bp := fc.makeBorrowPath(e.Receiver, p)
					if e.Type != nil && e.Type.Mutable {
						return nil, []borrowPath{bp}, true
					}
					return []borrowPath{bp}, nil, true
				}
			}
		}
	case *hir.StringOpExpr:
		if (e.Op == hir.StrAsBytes || e.Op == hir.StrCStr) && e.Receiver != nil {
			if p, pok := exprToPath(e.Receiver); pok {
				return []borrowPath{fc.makeBorrowPath(e.Receiver, p)}, nil, true
			}
		}
	case *hir.CallExpr:
		if e.Type != nil && findSecondClassType(e.Type) != nil {
			var src hir.Expr
			if e.IsMethod && e.Receiver != nil {
				src = e.Receiver
			} else if len(e.Args) >= 1 {
				for i, a := range e.Args {
					mode := hir.ModeRead
					if i < len(e.ArgModes) {
						mode = e.ArgModes[i]
					}
					if mode == hir.ModeMut || findSecondClassType(a.ExprType()) != nil || !fc.prog.IsCopy(a.ExprType()) {
						src = a
						break
					}
				}
				if src == nil {
					src = e.Args[0]
				}
			}
			if src != nil {
				if p, pok := exprToPath(src); pok {
					if e.Type.Kind == hir.TypeView {
						rootID := fc.pathRootVarID(src)
						r, w := ExpandViewPaths(fc.prog, p, e.Type.Name)
						var br, bw []borrowPath
						for _, rp := range r {
							br = append(br, borrowPath{rootVarID: rootID, path: rp, viewName: e.Type.Name})
						}
						for _, wp := range w {
							bw = append(bw, borrowPath{rootVarID: rootID, path: wp, viewName: e.Type.Name})
						}
						return br, bw, true
					}
					bp := fc.makeBorrowPath(src, p)
					if e.Type.Mutable || (e.IsMethod && e.ReceiverMode == hir.ModeMut) {
						return nil, []borrowPath{bp}, true
					}
					return []borrowPath{bp}, nil, true
				}
			}
		}
	case *hir.UnionWrapExpr:
		return fc.extractLocalBorrow(e.Value)
	case *hir.NarrowMemberExpr:
		return fc.extractLocalBorrow(e.Base)
	case *hir.UnionSubsetExpr:
		return fc.extractLocalBorrow(e.Base)
	case *hir.IdentExpr:
		if e.IsConst {
			return nil, nil, false
		}
		v := fc.lookupVar(e.Name)
		if v == nil {
			return nil, nil, false
		}
		for _, frame := range fc.borrowFrames {
			for _, b := range frame.borrows {
				if b.varID == v.id {
					r := make([]borrowPath, len(b.reads))
					copy(r, b.reads)
					w := make([]borrowPath, len(b.writes))
					copy(w, b.writes)
					return r, w, true
				}
			}
		}
	}
	return nil, nil, false
}

func (fc *fnChecker) exprLocalEscapeOrigin(expr hir.Expr) (span.Span, bool) {
	if expr == nil {
		return span.Span{}, false
	}
	switch e := expr.(type) {
	case *hir.FnRefExpr:
		return span.Span{}, false

	case *hir.CallExpr:
		if e.InScope && e.SpawnResult != nil {
			return e.Span, true
		}
		return span.Span{}, false

	case *hir.MoveExpr:
		return fc.exprLocalEscapeOrigin(e.Value)

	case *hir.UnaryExpr:
		if e.Op == hir.UnaryAddrOf || e.Op == hir.UnaryAddrOfMut {
			if e.IsLocalAddr {
				return e.Span, true
			}
			if orig, ok := fc.addrOperandTainted(e.Operand); ok {
				return orig, true
			}
		}
		return span.Span{}, false

	case *hir.ViewProjExpr:
		if orig, ok := fc.addrOperandTainted(e.Target); ok {
			return orig, true
		}
		if name, ok := rootIdentName(e.Target); ok {
			if v := fc.lookupVar(name); v != nil && !v.isParam {
				return e.Span, true
			}
		}
		return span.Span{}, false

	case *hir.CollOpExpr:
		switch e.Op {
		case hir.ListAsSlice, hir.SliceSplitAt, hir.SliceSplitAtMut, hir.SliceAsEndian:
			if e.Receiver != nil {
				if orig, ok := fc.addrOperandTainted(e.Receiver); ok {
					return orig, true
				}
				if name, ok := rootIdentName(e.Receiver); ok {
					if v := fc.lookupVar(name); v != nil && !v.isParam {
						return e.Span, true
					}
				}
			}
		}
		return span.Span{}, false

	case *hir.SliceRangeExpr:
		if name, ok := rootIdentName(e.Target); ok {
			if v := fc.lookupVar(name); v != nil {
				if orig, tainted := fc.taint[v.id]; tainted {
					return orig, true
				}
				if tt := e.Target.ExprType(); tt != nil && tt.Kind == hir.TypeArray {
					borrowedParam := v.isParam && (v.paramMode == hir.ModeRead || v.paramMode == hir.ModeMut)
					if !v.isSelf && !borrowedParam {
						return e.Span, true
					}
				}
			}
		}
		return span.Span{}, false

	case *hir.IdentExpr:
		if e.IsConst {
			return span.Span{}, false
		}
		if v := fc.lookupVar(e.Name); v != nil {
			if orig, ok := fc.taint[v.id]; ok {
				return orig, true
			}
		}
		return span.Span{}, false

	case *hir.FieldExpr:
		return fc.exprLocalEscapeOrigin(e.Target)

	case *hir.TupleIndexExpr:
		return fc.exprLocalEscapeOrigin(e.Target)

	case *hir.TupleLitExpr:
		for _, el := range e.Elems {
			if orig, ok := fc.exprLocalEscapeOrigin(el); ok {
				return orig, true
			}
		}
		return span.Span{}, false

	case *hir.UnionWrapExpr:
		return fc.exprLocalEscapeOrigin(e.Value)

	case *hir.NarrowMemberExpr:
		return fc.exprLocalEscapeOrigin(e.Base)

	case *hir.UnionSubsetExpr:
		return fc.exprLocalEscapeOrigin(e.Base)

	case *hir.CoalesceExpr:
		if orig, ok := fc.exprLocalEscapeOrigin(e.Left); ok {
			return orig, true
		}
		return fc.exprLocalEscapeOrigin(e.Right)

	case *hir.TryExpr:
		return fc.exprLocalEscapeOrigin(e.Expr)

	case *hir.DivergeExpr:
		return span.Span{}, false

	case *hir.FStringExpr:
		return span.Span{}, false

	case *hir.BuiltinExpr:
		if e.Name == "bitcast" {
			for _, arg := range e.Args {
				if orig, ok := fc.exprLocalEscapeOrigin(arg); ok {
					return orig, true
				}
			}
		}
		return span.Span{}, false

	case *hir.ConvertExpr:
		if e.Kind == hir.ConvertBitcast {
			return fc.exprLocalEscapeOrigin(e.Src)
		}
		return span.Span{}, false

	case *hir.CascadeExpr:
		return fc.exprLocalEscapeOrigin(e.Target)

	case *hir.UnsafeExpr:
		if e.Body != nil {
			return fc.exprLocalEscapeOrigin(e.Body.TailExpr)
		}
		return span.Span{}, false

	case *hir.BlockExpr:
		if e.Block != nil {
			return fc.exprLocalEscapeOrigin(e.Block.TailExpr)
		}
		return span.Span{}, false

	case *hir.IfExpr:
		if e.Then != nil {
			if orig, ok := fc.exprLocalEscapeOrigin(e.Then.TailExpr); ok {
				return orig, true
			}
		}
		return fc.exprLocalEscapeOrigin(e.Else)

	case *hir.SwitchExpr:
		for _, arm := range e.Arms {
			if arm != nil && arm.Body != nil {
				if orig, ok := fc.exprLocalEscapeOrigin(arm.Body.TailExpr); ok {
					return orig, true
				}
			}
		}
		return span.Span{}, false

	default:
		return span.Span{}, false
	}
}

func (fc *fnChecker) addrOperandTainted(expr hir.Expr) (span.Span, bool) {
	switch e := expr.(type) {
	case *hir.UnaryExpr:
		if e.Op == hir.UnaryDeref {
			return fc.exprLocalEscapeOrigin(e.Operand)
		}
		return span.Span{}, false
	case *hir.PtrFieldExpr:
		return fc.exprLocalEscapeOrigin(e.Ptr)
	case *hir.FieldExpr:
		return fc.addrOperandTainted(e.Target)
	case *hir.TupleIndexExpr:
		return fc.addrOperandTainted(e.Target)
	case *hir.NarrowMemberExpr:
		return fc.addrOperandTainted(e.Base)
	case *hir.UnionSubsetExpr:
		return fc.addrOperandTainted(e.Base)
	case *hir.IndexExpr:
		if tt := e.Target.ExprType(); tt != nil && tt.Kind == hir.TypePtr {
			return fc.exprLocalEscapeOrigin(e.Target)
		}
		return fc.addrOperandTainted(e.Target)
	default:
		return span.Span{}, false
	}
}

// --- NLL Last-Use Scanner ---

func findLastUseInBlock(blk *hir.Block, declIdx int, name string) int {
	last := declIdx
	for j := declIdx + 1; j < len(blk.Stmts); j++ {
		st := blk.Stmts[j]
		if stmtUsesIdent(st, name) {
			last = j
		}
		if stmtShadowsIdent(st, name) {
			return last
		}
	}
	if blk.TailExpr != nil && exprUsesIdent(blk.TailExpr, name) {
		last = len(blk.Stmts)
	}
	return last
}

func stmtShadowsIdent(stmt hir.Stmt, name string) bool {
	switch s := stmt.(type) {
	case *hir.LetStmt:
		return s.Name == name
	case *hir.LetTupleStmt:
		for _, n := range s.Names {
			if n == name {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func blockUsesIdent(blk *hir.Block, name string) bool {
	if blk == nil {
		return false
	}
	for _, st := range blk.Stmts {
		if stmtUsesIdent(st, name) {
			return true
		}
		if stmtShadowsIdent(st, name) {
			return false
		}
	}
	return exprUsesIdent(blk.TailExpr, name)
}

func stmtUsesIdent(stmt hir.Stmt, name string) bool {
	if stmt == nil {
		return false
	}
	switch s := stmt.(type) {
	case *hir.LetStmt:
		return exprUsesIdent(s.Init, name)
	case *hir.LetTupleStmt:
		return exprUsesIdent(s.Init, name)
	case *hir.ReturnStmt:
		return exprUsesIdent(s.Value, name)
	case *hir.BecomeStmt:
		return exprUsesIdent(s.Call, name)
	case *hir.WhileStmt:
		return exprUsesIdent(s.Cond, name) || blockUsesIdent(s.Body, name)
	case *hir.ForInStmt:
		if exprUsesIdent(s.Lo, name) || exprUsesIdent(s.Hi, name) || exprUsesIdent(s.Coll, name) {
			return true
		}
		if s.KeyVar == name || s.ValVar == name {
			return false
		}
		return blockUsesIdent(s.Body, name)
	case *hir.ForClauseStmt:
		if stmtUsesIdent(s.Init, name) {
			return true
		}
		if stmtShadowsIdent(s.Init, name) {
			return false
		}
		return exprUsesIdent(s.Cond, name) || stmtUsesIdent(s.Post, name) || blockUsesIdent(s.Body, name)
	case *hir.AssignStmt:
		return exprUsesIdent(s.LHS, name) || exprUsesIdent(s.RHS, name)
	case *hir.ExprStmt:
		return exprUsesIdent(s.Expr, name)
	default:
		return false
	}
}

func exprUsesIdent(expr hir.Expr, name string) bool {
	if expr == nil {
		return false
	}
	switch e := expr.(type) {
	case *hir.IdentExpr:
		return !e.IsConst && e.Name == name
	case *hir.MoveExpr:
		return exprUsesIdent(e.Value, name)
	case *hir.UnionWrapExpr:
		return exprUsesIdent(e.Value, name)
	case *hir.TypeTestExpr:
		return exprUsesIdent(e.Value, name)
	case *hir.NarrowMemberExpr:
		return exprUsesIdent(e.Base, name)
	case *hir.UnionSubsetExpr:
		return exprUsesIdent(e.Base, name)
	case *hir.CoalesceExpr:
		return exprUsesIdent(e.Left, name) || exprUsesIdent(e.Right, name)
	case *hir.TryExpr:
		return exprUsesIdent(e.Expr, name)
	case *hir.DivergeExpr:
		if rs, ok := e.Stmt.(*hir.ReturnStmt); ok && rs.Value != nil {
			return exprUsesIdent(rs.Value, name)
		}
		if es, ok := e.Stmt.(*hir.ExprStmt); ok {
			return exprUsesIdent(es.Expr, name)
		}
		return false
	case *hir.FStringExpr:
		for _, p := range e.Parts {
			if p.IsExpr && exprUsesIdent(p.Expr, name) {
				return true
			}
		}
		return false
	case *hir.UnaryExpr:
		return exprUsesIdent(e.Operand, name)
	case *hir.BinaryExpr:
		return exprUsesIdent(e.Left, name) || exprUsesIdent(e.Right, name)
	case *hir.CallExpr:
		if exprUsesIdent(e.Receiver, name) || exprUsesIdent(e.Callee, name) {
			return true
		}
		for _, a := range e.Args {
			if exprUsesIdent(a, name) {
				return true
			}
		}
		return false
	case *hir.EnumCtorExpr:
		for _, a := range e.Args {
			if exprUsesIdent(a, name) {
				return true
			}
		}
		return false
	case *hir.BuiltinExpr:
		for _, a := range e.Args {
			if exprUsesIdent(a, name) {
				return true
			}
		}
		return false
	case *hir.ConvertExpr:
		return exprUsesIdent(e.Src, name)
	case *hir.VecOpExpr:
		if exprUsesIdent(e.Receiver, name) {
			return true
		}
		for _, a := range e.Args {
			if exprUsesIdent(a, name) {
				return true
			}
		}
		return false
	case *hir.CollOpExpr:
		if exprUsesIdent(e.Receiver, name) {
			return true
		}
		for _, a := range e.Args {
			if exprUsesIdent(a, name) {
				return true
			}
		}
		return false
	case *hir.StringOpExpr:
		if exprUsesIdent(e.Receiver, name) {
			return true
		}
		for _, a := range e.Args {
			if exprUsesIdent(a, name) {
				return true
			}
		}
		return false
	case *hir.EndianMemOpExpr:
		if exprUsesIdent(e.Receiver, name) {
			return true
		}
		for _, a := range e.Args {
			if exprUsesIdent(a, name) {
				return true
			}
		}
		return false
	case *hir.MathOpExpr:
		for _, a := range e.Args {
			if exprUsesIdent(a, name) {
				return true
			}
		}
		return false
	case *hir.OsOpExpr:
		for _, a := range e.Args {
			if exprUsesIdent(a, name) {
				return true
			}
		}
		return false
	case *hir.FieldExpr:
		return e != nil && exprUsesIdent(e.Target, name)
	case *hir.PtrFieldExpr:
		return exprUsesIdent(e.Ptr, name)
	case *hir.TupleIndexExpr:
		return exprUsesIdent(e.Target, name)
	case *hir.IndexExpr:
		return exprUsesIdent(e.Target, name) || exprUsesIdent(e.Index, name)
	case *hir.SliceRangeExpr:
		return exprUsesIdent(e.Target, name) || exprUsesIdent(e.Hi, name) || exprUsesIdent(e.Lo, name)
	case *hir.CascadeExpr:
		if exprUsesIdent(e.Target, name) {
			return true
		}
		for _, st := range e.Steps {
			if (st.Field != nil && exprUsesIdent(st.Field, name)) ||
				(st.Index != nil && exprUsesIdent(st.Index, name)) ||
				(st.Call != nil && exprUsesIdent(st.Call, name)) ||
				(st.Value != nil && exprUsesIdent(st.Value, name)) {
				return true
			}
		}
		return false
	case *hir.StructLitExpr:
		for _, f := range e.Fields {
			if exprUsesIdent(f.Value, name) {
				return true
			}
		}
		return false
	case *hir.ArrayLitExpr:
		for _, el := range e.Elems {
			if exprUsesIdent(el, name) {
				return true
			}
		}
		return false
	case *hir.TupleLitExpr:
		for _, el := range e.Elems {
			if exprUsesIdent(el, name) {
				return true
			}
		}
		return false
	case *hir.BlockExpr:
		return blockUsesIdent(e.Block, name)
	case *hir.IfExpr:
		return exprUsesIdent(e.Cond, name) || blockUsesIdent(e.Then, name) || exprUsesIdent(e.Else, name)
	case *hir.SwitchExpr:
		if exprUsesIdent(e.Scrutinee, name) {
			return true
		}
		for _, arm := range e.Arms {
			if arm == nil {
				continue
			}
			shadowed := false
			for _, item := range arm.Items {
				if e.Tagless && exprUsesIdent(item.Cond, name) {
					return true
				}
				for _, b := range item.Bindings {
					if b.Name == name {
						shadowed = true
					}
				}
			}
			if !shadowed && blockUsesIdent(arm.Body, name) {
				return true
			}
		}
		return false
	case *hir.UnsafeExpr:
		return blockUsesIdent(e.Body, name)
	case *hir.ScopeExpr:
		return blockUsesIdent(e.Body, name)
	case *hir.SliceFromRawExpr:
		return exprUsesIdent(e.Ptr, name) || exprUsesIdent(e.Count, name)
	case *hir.ViewProjExpr:
		return exprUsesIdent(e.Target, name)
	case *hir.ClosureExpr:
		for _, capInfo := range e.Captures {
			if capInfo.Name == name {
				return true
			}
		}
		return blockUsesIdent(e.Body, name)
	case *hir.AsmExpr:
		for _, op := range e.Operands {
			if exprUsesIdent(op.Expr, name) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

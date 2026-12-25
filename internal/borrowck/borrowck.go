package borrowck

import (
	"fmt"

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

	// 1. Second-class borrow check (E0301) on struct declarations.
	checkStructSecondClass(prog, emit)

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

func checkStructSecondClass(prog *hir.Program, emit func(span.Diagnostic)) {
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
					Help: "slices (`[]T`, `mut []T`) and `view` types may only be used as parameters or local borrows, not stored in structs",
				})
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
	case hir.TypeArray, hir.TypeOwn:
		return findSecondClassType(t.Elem)
	default:
		return nil
	}
}

func containsOwn(prog *hir.Program, t *hir.Type) bool {
	return containsOwnRec(prog, t, map[string]bool{})
}

func containsOwnRec(prog *hir.Program, t *hir.Type, visiting map[string]bool) bool {
	if t == nil {
		return false
	}
	switch t.Kind {
	case hir.TypeOwn:
		return true
	case hir.TypeArray:
		return containsOwnRec(prog, t.Elem, visiting)
	case hir.TypeStruct:
		if prog == nil || visiting[t.Name] {
			return false
		}
		sd := prog.Structs[t.Name]
		if sd == nil {
			return false
		}
		visiting[t.Name] = true
		defer delete(visiting, t.Name)
		for _, fname := range sd.Order {
			if containsOwnRec(prog, sd.Fields[fname].Type, visiting) {
				return true
			}
		}
		return false
	default:
		return false
	}
}

type varInfo struct {
	id        int
	name      string
	typ       *hir.Type
	declSpan  span.Span
	ownsDrop  bool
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
	varID      int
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
	breakStates    []flowState
	continueStates []flowState
}

type fnChecker struct {
	prog         *hir.Program
	fn           *hir.FuncDef
	emit         func(span.Diagnostic)
	inUnsafe     bool
	nextVarID    int
	vars         map[int]*varInfo
	scopes       []map[string]int
	moves        map[int]varMoveState
	taint        map[int]span.Span
	borrowFrames []*borrowFrame
	loops        []*loopCtx
	diverged     bool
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
	fc.pushScope()
	for _, p := range fc.fn.Params {
		if p == nil {
			continue
		}
		ownsDrop := p.Mode == hir.ModeMove && containsOwn(fc.prog, p.Type)
		fc.defineVar(p.Name, p.Type, p.Span, ownsDrop, p.IsSelf, true, p.Mode)
	}
	fc.checkBlock(fc.fn.Body)
	fc.popScope()
}

func (fc *fnChecker) pushScope() {
	fc.scopes = append(fc.scopes, make(map[string]int))
}

func (fc *fnChecker) popScope() {
	if len(fc.scopes) == 0 {
		return
	}
	top := fc.scopes[len(fc.scopes)-1]
	fc.scopes = fc.scopes[:len(fc.scopes)-1]
	for _, id := range top {
		delete(fc.moves, id)
		delete(fc.taint, id)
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
	v := &varInfo{
		id:        id,
		name:      name,
		typ:       typ,
		declSpan:  declSpan,
		ownsDrop:  ownsDrop,
		isSelf:    isSelf,
		isParam:   isParam,
		paramMode: paramMode,
	}
	fc.vars[id] = v
	if len(fc.scopes) > 0 {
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
	if len(states) == 0 {
		return flowState{
			moves: make(map[int]varMoveState),
			taint: make(map[int]span.Span),
		}
	}
	out := flowState{
		moves: make(map[int]varMoveState),
		taint: make(map[int]span.Span),
	}

	// Collect all var IDs present in any state's moves map.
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

		ownsDrop := containsOwn(fc.prog, s.Type)
		v := fc.defineVar(s.Name, s.Type, s.Span, ownsDrop, false, false, hir.ModeMove)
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

	case *hir.ReturnStmt:
		if s.Value != nil {
			fc.checkExpr(s.Value, true)
		}
		fc.diverged = true

	case *hir.BecomeStmt:
		if s.Call != nil {
			// Check the call itself (unsafe, exclusivity, moves) first, so
			// `become next(move x)` marks `x` moved before the live-Own check.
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
		// Reject `become` if any owned `Own<T>` variable may still be live.
		fc.checkNoLiveOwnAtBecome(s.Span)
		fc.diverged = true

	case *hir.BreakStmt:
		if n := len(fc.loops); n > 0 {
			fc.loops[n-1].breakStates = append(fc.loops[n-1].breakStates, fc.snapshot())
		}
		fc.diverged = true

	case *hir.ContinueStmt:
		if n := len(fc.loops); n > 0 {
			fc.loops[n-1].continueStates = append(fc.loops[n-1].continueStates, fc.snapshot())
		}
		fc.diverged = true

	case *hir.WhileStmt:
		fc.checkWhile(s)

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
	lc := &loopCtx{}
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

	// If iteration 1 introduced new moves or local-borrow taint on loop-back
	// paths, re-check once against the merged entry state to catch cross-iteration
	// E0305 / E0306 violations. `emit` deduplicates identical diagnostics.
	finalAfterCond := afterCond
	breakStates := lc.breakStates
	if stateChanged(entry, nextEntry) {
		fc.restore(nextEntry)
		fc.diverged = false
		fc.checkExpr(s.Cond, false)
		finalAfterCond = fc.snapshot()

		lc2 := &loopCtx{}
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

func (fc *fnChecker) checkAssign(blk *hir.Block, idx int, s *hir.AssignStmt, frame *borrowFrame) {
	// Evaluate RHS first so `x = move x;` checks `x` before clearing moved state.
	fc.checkExpr(s.RHS, s.Op == hir.AssignEq)

	if s.Op == hir.AssignEq {
		if id, ok := s.LHS.(*hir.IdentExpr); ok {
			if p, pok := exprToPath(s.LHS); pok {
				bp := fc.makeBorrowPath(s.LHS, p)
				fc.checkAccessAgainstActiveBorrows(nil, []borrowPath{bp}, s.LHS.ExprSpan())
			}
			if v := fc.lookupVar(id.Name); v != nil {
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

	// Field, index, deref, or compound assignment: LHS must be valid and unmoved.
	fc.checkPlaceSubExprs(s.LHS)
	if p, ok := exprToPath(s.LHS); ok {
		if isDirectPlace(s.LHS) {
			fc.checkPathNotMoved(s.LHS, p)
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
	// Only replace an existing borrow when assigning in the exact owning block frame.
	for i, b := range frame.borrows {
		if b.varID == v.id {
			if isBorrow {
				b.reads = reads
				b.writes = writes
				b.originSpan = rhs.ExprSpan()
			} else {
				frame.borrows = append(frame.borrows[:i], frame.borrows[i+1:]...)
			}
			return
		}
	}
	if isBorrow {
		// Check if v already has a borrow in an outer block frame (nested conditional re-assignment).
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

func (fc *fnChecker) checkNoLiveOwnAtBecome(becomeSpan span.Span) {
	// Collect active varIDs sorted by declaration order (id ascending).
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
				{Span: becomeSpan, Message: "`become` discards this frame before dropping live `Own<T>` values", Primary: true},
				{Span: v.declSpan, Message: fmt.Sprintf("`%s` declared here and not definitely moved before `become`", v.name)},
			},
			Help: fmt.Sprintf("consume or `move %s` before the `become` call", v.name),
		})
	}
}

// --- Expressions ---

func (fc *fnChecker) checkExpr(expr hir.Expr, isConsume bool) {
	if expr == nil {
		return
	}
	switch e := expr.(type) {
	case *hir.IntLitExpr, *hir.FloatLitExpr, *hir.StringLitExpr, *hir.CharLitExpr, *hir.BoolLitExpr, *hir.EnumLitExpr, *hir.ErrorExpr:
		return

	case *hir.IdentExpr:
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

	case *hir.BitSliceExpr:
		fc.checkExpr(e.Target, false)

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

	case *hir.BuiltinExpr:
		for _, arg := range e.Args {
			fc.checkExpr(arg, false)
		}

	case *hir.ConvertExpr:
		fc.checkExpr(e.Src, false)

	case *hir.VecOpExpr:
		fc.checkVecOp(e)

	case *hir.StructLitExpr:
		for _, f := range e.Fields {
			fc.checkExpr(f.Value, true)
		}

	case *hir.ArrayLitExpr:
		for _, el := range e.Elems {
			fc.checkExpr(el, true)
		}

	case *hir.BlockExpr:
		fc.checkBlockValue(e.Block, isConsume)

	case *hir.IfExpr:
		fc.checkIf(e, isConsume)

	case *hir.MatchExpr:
		fc.checkMatch(e, isConsume)

	case *hir.UnsafeExpr:
		prev := fc.inUnsafe
		fc.inUnsafe = true
		fc.checkBlockValue(e.Body, isConsume)
		fc.inUnsafe = prev

	case *hir.AsmExpr:
		if !fc.inUnsafe {
			fc.emit(span.Diagnostic{
				Code:     "E0308",
				Severity: span.SeverityError,
				Message:  "inline assembly `asm!` requires an `unsafe` block",
				Labels:   []span.Label{{Span: e.Span, Message: "`asm!` outside `unsafe`", Primary: true}},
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
}

func (fc *fnChecker) checkCall(e *hir.CallExpr) {
	if e.IsExtern && !fc.inUnsafe {
		fc.emit(span.Diagnostic{
			Code:     "E0308",
			Severity: span.SeverityError,
			Message:  fmt.Sprintf("calling `extern \"C\"` function `%s` requires an `unsafe` block", e.CalleeName),
			Labels:   []span.Label{{Span: e.Span, Message: "extern call outside `unsafe`", Primary: true}},
		})
	}

	participants := make([]callParticipant, 0, len(e.Args)+1)

	if e.IsMethod && e.Receiver != nil {
		fc.checkCallArgExpr(e.Receiver)
		r, w := fc.extractCallAccess(e.Receiver, e.ReceiverMode, e.ReceiverViewProjected, e.ReceiverViewName)
		participants = append(participants, callParticipant{
			label:  "receiver",
			span:   e.Receiver.ExprSpan(),
			reads:  r,
			writes: w,
		})
	}

	for i, arg := range e.Args {
		fc.checkCallArgExpr(arg)
		mode := hir.ModeIn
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
			label:  fmt.Sprintf("argument %d", i+1),
			span:   arg.ExprSpan(),
			reads:  r,
			writes: w,
		})
	}

	// Disjoint-path exclusivity across all receiver/argument pairs.
	fc.checkCallPairConflicts(participants, e.CalleeName)

	// Check every participant against active local borrows.
	for _, part := range participants {
		fc.checkAccessAgainstActiveBorrows(part.reads, part.writes, part.span)
	}

	// Apply ownership moves after exclusivity checking.
	if e.IsMethod && e.Receiver != nil && e.ReceiverMode == hir.ModeMove && !fc.prog.IsCopy(e.Receiver.ExprType()) {
		if p, ok := exprToPath(e.Receiver); ok && isDirectPlace(e.Receiver) {
			fc.markMoved(e.Receiver, p)
		}
	}
	for i, arg := range e.Args {
		if i < len(e.ArgModes) && e.ArgModes[i] == hir.ModeMove && !fc.prog.IsCopy(arg.ExprType()) {
			if p, ok := exprToPath(arg); ok && isDirectPlace(arg) {
				fc.markMoved(arg, p)
			}
		}
	}
}

func (fc *fnChecker) checkVecOp(e *hir.VecOpExpr) {
	participants := make([]callParticipant, 0, len(e.Args)+1)
	if e.Receiver != nil {
		fc.checkCallArgExpr(e.Receiver)
		r, w := fc.extractCallAccess(e.Receiver, hir.ModeIn, false, "")
		participants = append(participants, callParticipant{
			label:  "receiver",
			span:   e.Receiver.ExprSpan(),
			reads:  r,
			writes: w,
		})
	}
	for i, arg := range e.Args {
		fc.checkCallArgExpr(arg)
		mode := hir.ModeIn
		if i < len(e.ArgModes) {
			mode = e.ArgModes[i]
		}
		r, w := fc.extractCallAccess(arg, mode, false, "")
		participants = append(participants, callParticipant{
			label:  fmt.Sprintf("argument %d", i+1),
			span:   arg.ExprSpan(),
			reads:  r,
			writes: w,
		})
	}
	fc.checkCallPairConflicts(participants, "vector op")
	for _, part := range participants {
		fc.checkAccessAgainstActiveBorrows(part.reads, part.writes, part.span)
	}
}

func (fc *fnChecker) checkCallArgExpr(e hir.Expr) {
	if e == nil {
		return
	}
	switch a := e.(type) {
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
		if p, ok := exprToPath(a); ok {
			fc.checkPathNotMoved(a, p)
		}
		return
	case *hir.FieldExpr, *hir.IndexExpr:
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
		if mode == hir.ModeIn {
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
				if mode == hir.ModeInout || mode == hir.ModeMove {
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
		if (a.Type != nil && a.Type.Mutable) || mode == hir.ModeInout || mode == hir.ModeMove {
			return nil, []borrowPath{bp}
		}
		return []borrowPath{bp}, nil

	default:
		p, ok := exprToPath(e)
		if !ok {
			return nil, nil
		}
		bp := fc.makeBorrowPath(e, p)
		if mode == hir.ModeInout || mode == hir.ModeMove {
			return nil, []borrowPath{bp}
		}
		return []borrowPath{bp}, nil
	}
}

func (fc *fnChecker) checkCallPairConflicts(parts []callParticipant, callee string) {
	for i := 0; i < len(parts); i++ {
		for j := i + 1; j < len(parts); j++ {
			a, b := parts[i], parts[j]
			if w, other, conflict := findConflict(a.writes, b.reads, b.writes); conflict {
				fc.emitConflict(callee, a, b, w, other)
				continue
			}
			if w, other, conflict := findConflict(b.writes, a.reads, a.writes); conflict {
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
			// Check our writes against active borrow's reads and writes.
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
			// Check our reads against active borrow's writes.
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
			fc.diverged = false
		} else {
			fc.restore(mergeStates([]flowState{afterCond, thenState}))
			fc.diverged = false
		}
		return
	}

	fc.restore(afterCond)
	fc.diverged = false
	switch el := e.Else.(type) {
	case *hir.BlockExpr:
		fc.checkBlockValue(el.Block, isConsume)
	case *hir.IfExpr:
		fc.checkIf(el, isConsume)
	default:
		fc.checkExpr(el, isConsume)
	}
	elseDiv := fc.diverged
	elseState := fc.snapshot()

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

func (fc *fnChecker) checkMatch(e *hir.MatchExpr, isConsume bool) {
	fc.checkExpr(e.Scrutinee, false)
	base := fc.snapshot()

	hasCatchAll := e.PatPlan != nil
	var liveStates []flowState

	for _, arm := range e.Arms {
		if arm == nil {
			continue
		}
		if arm.Kind == hir.ArmWildcard {
			hasCatchAll = true
		}
		fc.restore(base)
		fc.diverged = false
		fc.pushScope()
		for _, b := range arm.Bindings {
			fc.defineVar(b.Name, b.Type, b.Span, false, false, false, hir.ModeIn)
		}
		fc.checkBlockValue(arm.Body, isConsume)
		armDiv := fc.diverged
		armState := fc.snapshot()
		fc.popScope()

		if !armDiv {
			liveStates = append(liveStates, armState)
		}
	}

	if e.Diverges || (len(liveStates) == 0 && len(e.Arms) > 0 && hasCatchAll) {
		fc.diverged = true
		return
	}
	if !hasCatchAll {
		liveStates = append(liveStates, base)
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

	case *hir.FieldExpr:
		fc.checkPlaceSubExprs(e.Target)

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

	case *hir.BitSliceExpr:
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
			})
			return
		}
	}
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

func (fc *fnChecker) extractLocalBorrow(init hir.Expr) (reads []borrowPath, writes []borrowPath, ok bool) {
	if init == nil {
		return nil, nil, false
	}
	switch e := init.(type) {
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
	case *hir.IdentExpr:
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

	case *hir.SliceRangeExpr:
		if name, ok := rootIdentName(e.Target); ok {
			if v := fc.lookupVar(name); v != nil {
				if orig, tainted := fc.taint[v.id]; tainted {
					return orig, true
				}
				if tt := e.Target.ExprType(); tt != nil && tt.Kind == hir.TypeArray {
					borrowedParam := v.isParam && (v.paramMode == hir.ModeIn || v.paramMode == hir.ModeInout)
					if !v.isSelf && !borrowedParam {
						return e.Span, true
					}
				}
			}
		}
		return span.Span{}, false

	case *hir.IdentExpr:
		if v := fc.lookupVar(e.Name); v != nil {
			if orig, ok := fc.taint[v.id]; ok {
				return orig, true
			}
		}
		return span.Span{}, false

	case *hir.FieldExpr:
		return fc.exprLocalEscapeOrigin(e.Target)

	case *hir.BuiltinExpr:
		if e.Name == "bitcast" {
			for _, arg := range e.Args {
				if orig, ok := fc.exprLocalEscapeOrigin(arg); ok {
					return orig, true
				}
			}
		}
		return span.Span{}, false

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

	case *hir.MatchExpr:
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
	case *hir.FieldExpr:
		return fc.addrOperandTainted(e.Target)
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
		if ls, ok := st.(*hir.LetStmt); ok && ls.Name == name {
			// Stop after a shadowing declaration in the same block.
			return last
		}
	}
	if blk.TailExpr != nil && exprUsesIdent(blk.TailExpr, name) {
		last = len(blk.Stmts)
	}
	return last
}

func blockUsesIdent(blk *hir.Block, name string) bool {
	if blk == nil {
		return false
	}
	for _, st := range blk.Stmts {
		if stmtUsesIdent(st, name) {
			return true
		}
		if ls, ok := st.(*hir.LetStmt); ok && ls.Name == name {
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
	case *hir.ReturnStmt:
		return exprUsesIdent(s.Value, name)
	case *hir.BecomeStmt:
		return exprUsesIdent(s.Call, name)
	case *hir.WhileStmt:
		return exprUsesIdent(s.Cond, name) || blockUsesIdent(s.Body, name)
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
		return e.Name == name
	case *hir.UnaryExpr:
		return exprUsesIdent(e.Operand, name)
	case *hir.BinaryExpr:
		return exprUsesIdent(e.Left, name) || exprUsesIdent(e.Right, name)
	case *hir.CallExpr:
		if exprUsesIdent(e.Receiver, name) {
			return true
		}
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
	case *hir.FieldExpr:
		return exprUsesIdent(e.Target, name)
	case *hir.IndexExpr:
		return exprUsesIdent(e.Target, name) || exprUsesIdent(e.Index, name)
	case *hir.BitSliceExpr:
		return exprUsesIdent(e.Target, name)
	case *hir.SliceRangeExpr:
		return exprUsesIdent(e.Target, name) || exprUsesIdent(e.Hi, name) || exprUsesIdent(e.Lo, name)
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
	case *hir.BlockExpr:
		return blockUsesIdent(e.Block, name)
	case *hir.IfExpr:
		return exprUsesIdent(e.Cond, name) || blockUsesIdent(e.Then, name) || exprUsesIdent(e.Else, name)
	case *hir.MatchExpr:
		if exprUsesIdent(e.Scrutinee, name) {
			return true
		}
		for _, arm := range e.Arms {
			if arm == nil {
				continue
			}
			shadowed := false
			for _, b := range arm.Bindings {
				if b.Name == name {
					shadowed = true
					break
				}
			}
			if !shadowed && blockUsesIdent(arm.Body, name) {
				return true
			}
		}
		return false
	case *hir.UnsafeExpr:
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

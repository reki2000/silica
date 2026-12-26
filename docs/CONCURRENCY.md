# Silica Concurrency Specification (v0.4)

> 本書のコード例は旧構文（`switch` / `default:` / `while` / `?T` / `if let` / `a[lo:hi]`）で書かれている。現行の構文は [GRAMMAR.md](GRAMMAR.md) を参照。

本仕様書は、Silica プログラミング言語（`.slc`）における安全・直感的・高可読な Go チャネル風並行処理機構の言語仕様、型・借用検査規則、および Stage 0（Go 実装）/ Stage 1（自己ホスト実装 `self/`）における決定論的 C23 / `--portable-c` ローワリング仕様を定義する。

---

## 0. 設計目標と Silica コア原則との整合性

Silica の並行処理機構は、Go の CSP（チャネル通信と `select` による明快な並行パイプライン）の書きやすさと、Silica 独自の **ライフタイム注釈なし・単一所有権（`Move` / `Copy`）・第 2 級借用（`[]T`, `mut []T`, `view`）・決定的 `drop`** によるコンパイル時メモリ安全性・データ競合ゼロ保証を統合する。

すべての構文と意味論は Silica v0.2/v0.3 のコア設計原則に 100% 準拠する。

- **山括弧 `<...>` および矢印演算子 `<-` の完全排除**: ジェネリック型はすべて角括弧（`Chan[T]`, `Sender[T]`, `Receiver[T]`, `JoinHandle[T]`）を用い、送受信はメソッド構文と 0 引数呼び出し括弧省略（`tx.send(...)`, `rx.recv`）で表現する。
- **`@` は宣言属性のみ**: `@unsafe_send`, `@nonsend`, `@export(flutter)`, `@repr(c)` など宣言にのみ付与し、式中に `@` は一切導入しない。
- **最小限のコロン `:`**: 束縛・引数・構造体フィールドに `:` は用いない。`select` でも既存の `switch` と同じく `case ...:` および `default:` のアーム終端にのみ `:` を使用する。
- **パーサ側 ASI（セミコロン省略）との無曖昧な共存**: 改行による文終端・先頭 `.` / `..` による行継続・改行先頭 `(` の新規文開始規則と一切衝突しない LL(1) / Pratt 文法を維持する。
- **ライフタイム注釈ゼロでのデータ競合防止**: `'a` や `'static` のような注釈を導入せず、型構造から自動導出される `Send` / `Sync` 性質、明示的 `move` によるゼロコピー所有権移転、および `scope` ブロックにおける字句スコープ包摂検査と `view` 排他検査（`E0302`）のみでスレッド安全性を静的に保証する。
- **決定論的 C23 / `--portable-c` コード生成**: `Map` バケット非反復規則と挿入順 `List` 走査を厳守し、並行機能未使用時（`self/` コンパイラ自身のビルドを含む）にはスレッドランタイム出力をゼロに保つことで、`slc1 == slc2` バイト単位固定点と Zero-Go ブートストラップ（`bootstrap/slc_boot.c`）を維持する。

---

## 1. 設計判断と根拠 (Design Rationale)

### 1.1 なぜ `<-` 演算子ではなくメソッド + 0 引数括弧省略（`tx.send`, `rx.recv`）なのか

Go では `chan<- T`, `<-chan T`, `ch <- v`, `v := <-ch` の 4 箇所に `<-` 演算子が多重定義されているが、Silica では以下の理由からメソッド構文を採用する。

1. **視覚的ノイズの排除と `<` 比較演算子との非干渉**: Silica は `<...>` を文法から排除している。`<-` を導入すると `a <- b` と `a < -b` の字句的紛らわしさが生じるが、`tx.send(v)` と `rx.recv` には記号の曖昧さが一切ない。
2. **Silica の `move` 引数モードとの完全な統一**: Silica では所有権移転を呼び出し側で `list.push(move item)` のように明示する。メソッド構文 `tx.send(move frame)` は既存の関数・メソッド呼び出しの引数モード規則と完全に一致し、新しい演算子優先順位や特殊構文を必要としない。
3. **0 引数呼び出し括弧省略による Go 以上の簡潔さ**: Silica では 0 引数メソッドの `()` を省略できるため、受信は `let msg = rx.recv`、クローズは `tx.close`、複製は `tx.clone`、タスク待機は `h.join` と記述でき、`<-rx` よりも自然言語に近い高い可読性を実現する。
4. **`?T` オプショナル型との自然な統合**: `rx.recv` が `?T`（オープン中の受信で `some(v)`、クローズ済みかつ空で `none`）を返すことで、`if let v = rx.recv { ... }`、`rx.recv ?? fallback`、`switch rx.recv { ... }` といった Silica 既存のオプショナルイディオムがそのまま機能する。

### 1.2 なぜ単一 `Chan[T]` ハンドルではなく `(Sender[T], Receiver[T])` 分離 + `.clone`（MPMC）なのか

Silica の単一所有権（Move）モデル上で生産者と消費者がチャネルを共有する方式として、**`Chan[T]` をファクトリ名前空間とし、生成時に `(Sender[T], Receiver[T])` タプルへ分離する MPMC（Multi-Producer, Multi-Consumer）参照カウントハンドル方式**を採用する。

| 観点 | 単一 `Chan[T]` ハンドル方式の課題 | `(Sender[T], Receiver[T])` 分離方式の利点 |
| :--- | :--- | :--- |
| **RAII 自動クローズ** | 受信側も `Chan[T]` を保持するため、「最後の送信者が終了したこと」を `drop` 時に判別できず、`close` 忘れで `for v in ch` が永久デッドロックする。 | 送信参照数 `tx_count` と受信参照数 `rx_count` を分離管理できる。**最後の `Sender[T]` が `drop` された瞬間に `tx_count == 0` となり自動的にクローズ**され、待機中の全受信者が起床する（`WaitGroup` ボイラープレート不要）。 |
| **下流切断（早期 `break`）の安全な検知** | 受信者がループを `break` して抜けても送信側からは判別できず、送信者が永久ブロックしてタスクとメモリがリークする（Go で頻発する goroutine leak）。 | **最後の `Receiver[T]` が `drop` されると `rx_count == 0` となり**、`tx.send(move v)` はブロックせず即座に `v` を決定的に `drop` して `false` を返す。メモリリークもデッドロックも起きない。 |
| **方向安全性の表現** | Go の `ch chan<- Frame` / `ch <-chan Frame` のような難解な矢印の位置記法が必要になる。 | 関数シグネチャに `tx Sender[Frame]` / `rx Receiver[Frame]` と書くだけでデータの流れる方向が一目で分かり、誤方向操作が型エラーになる。 |
| **MPMC ワーカープール対応** | クローン可能。 | `Sender[T]` と `Receiver[T]` の**両方**が明示的 `.clone` を持つ。複数ワーカーが `rx.clone` で同一ジョブキューから並列に `for job in rx` でジョブを引き抜く Go 流ワーカープールを `Mutex` なしでそのまま記述できる。 |

### 1.3 タスク生成（`spawn`）と構造化並行性（`scope`）の二層モデル

Silica v0.3 はヒープクロージャを持たず、また Stage 1 自己ホストコンパイラ（`self/`）は Flat-Arena IR 上で高速かつ決定論的に C コードを生成する。これに合致するため、タスク生成は以下の二層で構成する。

1. **非スコープ `spawn`（`JoinHandle[T]` を返す独立スレッド）**:
   - `spawn worker(id, move rx, move tx)`（関数呼び出し形式）および `spawn(move rx, move tx, id) RetType { ... }`（明示キャプチャリスト付きインラインブロック形式）を提供する。
   - 暗黙キャプチャを禁止し、`Copy` 値または明示的 `move` による `Send` 型のみを受け渡す。呼び出し元スタックへのポインタや第 2 級借用は一切渡せないため、ライフタイム注釈なしでダングリングポインタが原理的に発生しない。
2. **構造化並行性 `scope s { s.spawn ... }`（ブロックスコープ同期バリア）**:
   - `scope s { ... }` の終端 `}` で、そのスコープ内で起動された全タスクの完了（join）をコンパイラとランタイムが保証する。
   - タスクが `scope s` より長生きしないことが静的に保証されるため、`scope s` の外側の変数に対する**不変スライス `[]T` の並列読み取り**や、**互いに素な変更可能 `view`（例: `mut gb as PpuWork` と `mut gb as ApuWork`）の並列書き込み**を、既存の借用チェッカ（`E0302`）をそのまま活用してライフタイム注釈ゼロで安全に許可できる。

---

## 2. チャネルとエンドポイント型 (`Chan[T]`, `Sender[T]`, `Receiver[T]`)

### 2.1 型とチャネル生成 API

`T` が `Send`（第 5 節参照）を満たす任意の型であるとき、以下の組み込みジェネリック型を提供する。

- `Chan[T]`: チャネル生成用の型名前空間（値としては実体化せず、関連関数 `new` / `with_cap` でエンドポイント対を生成する。`List[T].new` / `List[T].with_cap(n)` と同一の呼び出し規約）。
- `Sender[T]`: 送信エンドポイントハンドル（`Move` 型、`NeedsDrop == true`、8 バイト不透明ポインタ表現）。
- `Receiver[T]`: 受信エンドポイントハンドル（`Move` 型、`NeedsDrop == true`、8 バイト不透明ポインタ表現）。

```silica
// バッファなし（容量 0・ランデブー同期）チャネルの生成
let (tx, rx) = Chan[u64].new

// バッファ付き（容量 64 の FIFO リングバッファ）チャネルの生成
let (job_tx, job_rx) = Chan[Job].with_cap(64)
```

- `Chan[T].new`: 容量 `0` のランデブーチャネルを生成し、`(Sender[T], Receiver[T])`（初期カウント `tx_count = 1`, `rx_count = 1`）を返す。送信者と受信者が同時に揃った時点でスタック間ゼロコピー転送が行われる。
- `Chan[T].with_cap(cap usize)`: 容量 `cap` の有界リングバッファチャネルを生成し、`(Sender[T], Receiver[T])` を返す。`cap == 0` を渡した場合は `Chan[T].new` と同一のランデブーチャネルとなる（負数や符号付き整数は既存の `List[T].with_cap` と同様 `E0201`）。

> **不変 `self` レシーバ設計**: チャネル内部の同期は共有ヘッダのミューテックスによってスレッド安全に保護されるため、`Sender[T]` / `Receiver[T]` の全メソッド（`send`, `recv`, `close`, `clone` 等）は変更借用 `mut self` ではなく読み取り借用 `self` をとる。これにより `let (tx, rx) = ...` のまま `var` なしで送受信でき、構造体フィールドに格納された `Sender[T]` からも手軽に送信できる。一方、別スレッドへハンドルの所有権を渡す際は `Move` 型であるため明示的な `move tx` が強制される。

### 2.2 `Sender[T]` メソッド仕様

| シグネチャ | 説明 |
| :--- | :--- |
| `fn send(self, move val T) bool` *(T が Copy の場合は `val T`)* | ブロッキング送信。バッファに空きがあるか待機中の受信者がいれば `val` の所有権をチャネルへ移転し `true` を返す。満杯（または `cap == 0` で受信者不在）なら空きができるまでブロックする。すべての `Receiver[T]` が既に `drop` されている場合（`rx_count == 0`）はブロックせず、`val` を決定的に `drop` して `false` を返す。**明示的 `tx.close` 済みのチャネルへの `send` は実行時パニックとなる。** |
| `fn try_send(self, move val T) TrySend[T]` | 非ブロッキング送信。即座に転送・格納できれば `TrySend.Sent`、満杯（またはランデブー相手不在）なら所有権を呼び出し元へ返却する `TrySend.Full(val)`、明示クローズ済みまたは `rx_count == 0` なら `TrySend.Closed(val)` を返す。 |
| `fn close(self)` | チャネルを明示的にクローズ状態（`explicitly_closed = true`）にし、待機中の全受信者・送信者を起床させる。既に明示的 `close` 済みのチャネルに対する再度の `close` 呼び出しは実行時パニック（double-close panic）となる。 |
| `fn clone(self) Sender[T]` | 送信参照カウント `tx_count` をアトミックに +1 し、同一チャネルを指す新しい `Sender[T]` ハンドルを返す（MPMC ファンアウト用）。明示クローズ済みチャネルの `clone` も有効だが、クローズ状態は維持される。 |
| `fn is_closed(self) bool` | 明示クローズ済み、または `rx_count == 0`（送信不能状態）であれば `true` を返す。 |
| `fn len(self) usize` | 現在リングバッファ内に滞留している要素数のスナップショットを返す（`cap == 0` では常に `0`）。 |
| `fn cap(self) usize` | チャネルのバッファ容量を返す。 |

### 2.3 `Receiver[T]` メソッド仕様

| シグネチャ | 説明 |
| :--- | :--- |
| `fn recv(self) ?T` | ブロッキング受信。バッファ内要素または待機中の送信者から要素を 1 つ取り出し `some(val)` として所有権を返す。空かつ未クローズ（`tx_count > 0 && !explicitly_closed`）の間はブロックする。**クローズ済みかつバッファが空（drained）になった時点で `none` を返す。** |
| `fn try_recv(self) TryRecv[T]` | 非ブロッキング受信。即座に要素を取得できれば `TryRecv.Item(val)`、未クローズだが現在要素がなければ `TryRecv.Empty`、クローズ済みかつバッファが空なら `TryRecv.Closed` を返す。 |
| `fn clone(self) Receiver[T]` | 受信参照カウント `rx_count` をアトミックに +1 し、同一チャネルを指す新しい `Receiver[T]` ハンドルを返す（MPMC ワーカープール用）。複数の受信者が同時に待機する場合、各メッセージはいずれか **1 つの受信者のみ**に FIFO 順で配信される。 |
| `fn is_closed(self) bool` | 明示クローズ済みまたは `tx_count == 0` **かつ** バッファが空（今後 `recv` が永久に `none` のみを返す状態）であれば `true` を返す。 |
| `fn len(self) usize` | 現在リングバッファ内に滞留している要素数のスナップショットを返す。 |
| `fn cap(self) usize` | チャネルのバッファ容量を返す。 |

### 2.4 非ブロッキング結果型 (`TrySend[T]`, `TryRecv[T]`)

`Move` 型（例: `Own[FrameBuf]`, `String`, `List[u8]`）を非ブロッキング送信してバッファ満杯だった場合、値を勝手に破棄せず呼び出し元で再利用（プールへの返却や再試行）できるよう、ペイロード付き組み込みタグ付き `enum` を定義する。

```silica
enum TrySend[T] {
    Sent
    Full(T)
    Closed(T)
}

enum TryRecv[T] {
    Item(T)
    Empty
    Closed
}
```

- `TrySend[T]` 補助プロパティ（0 引数メソッド）: `.is_sent` (`bool`), `.is_full` (`bool`), `.is_closed` (`bool`)。
- `TryRecv[T]` 補助プロパティ（0 引数メソッド）: `.is_item` (`bool`), `.is_empty` (`bool`), `.is_closed` (`bool`)。
- `T` が `NeedsDrop` の場合、`TrySend[T]` および `TryRecv[T]` も自動的に `NeedsDrop` となり、`tx.try_send(move frame)` の戻り値を `switch` で取り出さずに捨てた場合でも、`Full(T)` / `Closed(T)` 内のペイロードは文終端で `slc_drop_TrySend_*` により決定的に解放される（メモリリークは一切発生しない）。

### 2.5 クローズ状態遷移と決定的 `drop` の意味論

チャネル共有オブジェクトは以下の 3 つのライフサイクル不変条件を持つ。

| イベント | 状態遷移と動作 |
| :--- | :--- |
| **`Sender[T]` の自動 `drop`** (`slc_drop_Sender_T`) | `tx_count` を `-1` する。`tx_count == 0` に達した場合、チャネルは**暗黙クローズ状態**に遷移し、`recv` / `select` で待機中の全受信者を起床させる。既に `tx.close` が呼ばれていた場合でも、`drop` がパニックすることは決してない。 |
| **明示的 `tx.close`** | `explicitly_closed` が既に `true` なら **double-close パニック**（`file:line` 付き）。そうでなければ `explicitly_closed = true` に設定し、待機中の全受信者を起床させる（待機中の他スレッドの `send` があれば closed-channel パニックで起床させる）。バッファ内に残っている送信済み要素は、受信者がすべて読み切るまで失われない。 |
| **`Receiver[T]` の自動 `drop`** (`slc_drop_Receiver_T`) | `rx_count` を `-1` する。`rx_count == 0` に達した場合、待機中の全送信者を起床させ（各 `send` は送信値を `drop` して `false` を返す）、これ以降の `send` も即座に `false` を返す。 |
| **最終解放** (`tx_count == 0 && rx_count == 0`) | リングバッファ内に未読の要素が残っており、`T` が `NeedsDrop` である場合、残存する全要素に対して `slc_drop_<T>` を順次実行してから、ミューテックスとチャネルヒープ領域を `free` する（ASan / LSan リークゼロ保証）。 |

### 2.6 `for` ループによるチャネル反復 (`for v in rx`)

`Receiver[T]` は `for ... in` ループの反復対象として直接指定できる。

```silica
// 要素のみ受け取る形式
for msg in rx {
    process(move msg)
}

// 0 始まりの受信通し番号 (usize) 付き形式
for idx, msg in rx {
    print_u64(idx.u64)
    process(move msg)
}
```

- **終了条件**: 各反復の先頭で `rx.recv` を実行し、`some(val)` の間は `msg` に束縛して本体ブロックを実行する。チャネルがクローズされバッファが完全に空になって `none` が返った時点でループを正常終了する。
- **要素の所有権移転**: `List[T]` に対する `for x in list`（要素の借用）とは異なり、チャネルからの受信は要素をデキューするため、**ループ変数 `msg` は `T` の完全な所有権を持つ**。`T` が `Move` 型であってもループ内で `move msg` として他関数や別チャネルへ移転でき、移転されなかった場合は各反復の終端（および `continue` / `break` / `return` 時）に逆順スコープ規則に従って自動的に `slc_drop_<T>` される。
- **ループ中の `rx` 借用保護**: ループ実行中、`rx` 自体は読み取り借用中（`activeBorrow`）として扱われるため、ループ本体内で `move rx` して消費しようとすると借用チェッカが `E0305` / `E0302` でコンパイル時に拒否する。

---

## 3. タスク生成 (`spawn`, `JoinHandle[T]`) と構造化並行性 (`scope`)

### 3.1 非スコープタスク生成 (`spawn`)

`spawn` 式は新しい OS スレッド（タスク）を起動し、その完了と戻り値 `R` を保持する `JoinHandle[R]` を即座に返す。呼び出し形式とインラインブロック形式の 2 種類をサポートする。

#### (1) 関数・メソッド呼び出し形式: `spawn callee(args...)`

```silica
fn checksum_worker(id u32, move rx Receiver[List[u8]]) u64 {
    var acc u64 = id.u64
    for chunk in rx {
        for i in 0..<chunk.len {
            acc = acc.rol(7) ^ chunk[i].u64
        }
    }
    acc
}

pub fn launch() {
    let (tx, rx) = Chan[List[u8]].with_cap(8)
    let handle = spawn checksum_worker(1, move rx) // JoinHandle[u64]
    var data = List[u8].new
    data.push(0xAA)
    tx.send(move data)
    tx.close
    let digest = handle.join
    digest.print_hex
}
```

- **引数・仮引数モード制約（`E0310`, `E0311`）**:
  非スコープ `spawn` で呼び出す関数のすべての仮引数は、以下のいずれかでなければならない。
  1. `Copy` かつ `Send` な値型（変更借用 `mut` が**付いていない**もの）。
  2. `move` 指定された `Send` 型（例: `move rx Receiver[T]`, `move buf Own[FrameBuf]`, `move name String`）。
  - 呼び出し元のスタックフレーム寿命に依存する変更借用引数（`mut x u32`）、非 `Copy` 型の暗黙読み取り借用引数（`s String`）、および第 2 級借用引数（`buf []u8`, `v CpuBus`）を持つ関数を非スコープ `spawn` すると、コンパイル時に `E0310` または `E0311` で拒否される。

#### (2) 明示キャプチャ付きインラインブロック形式: `spawn(captures...) RetType? { ... }`

短いタスクのためにトップレベル関数を別途定義せずに済むよう、**明示キャプチャリスト**を持つインライン `spawn` ブロックを提供する（キャプチャが 0 個で戻り値が `void` の場合は `spawn { ... }` と書ける）。

```silica
let (tx, rx) = Chan[String].with_cap(1)
let tag = String.from("worker-0")
let limit u32 = 100

let h = spawn(move tx, move tag, limit) u32 {
    var msg = move tag
    msg.push_str(":done=")
    msg.push_u64(limit.u64)
    tx.send(move msg)
    limit
}

if let s = rx.recv {
    os.println(s)
}
let count = h.join
```

- **暗黙キャプチャの完全禁止（`E0312`）**: ブロック `{ ... }` 内から参照できる外側ローカル変数は、`spawn(...)` のキャプチャリストに明示列挙されたものに限られる（トップレベル `const` および関数名は直接参照可）。列挙されていない外側ローカル変数を参照すると `E0312` となる。
- **キャプチャ要素の構文**:
  - `Move` 型のローカル変数は必ず `move ident` と記述する（`move` を省略すると `E0311`）。
  - `Copy` かつ `Send` なローカル変数は `ident` と記述し、起動時に値コピーされる。
  - 非スコープ `spawn(...)` では `mut ident` キャプチャは禁止される（`E0311`）。
- **戻り値型の省略規則**: `FnDecl` と同一規則により、`spawn(...)` の直後が `{` であれば戻り値型は `void`（結果型 `JoinHandle[void]`）、型 `R` が記述されていればブロック末尾式（または `return`）の型が `R`（`R: Send` 必須）となり、`JoinHandle[R]` を返す。

### 3.2 `JoinHandle[T]` のライフサイクルと安全規則

`JoinHandle[T]` は起動されたタスクの所有権を表す `Move` 型（`NeedsDrop == true`, `IsSend == IsSend(T)`）である。

| シグネチャ | 説明 |
| :--- | :--- |
| `fn join(move self) T` | タスクの終了まで呼び出し元スレッドをブロックし、タスクの戻り値 `T` を受け取る（`move self` 相当としてハンドル自身を消費するため、同一ハンドルに対する 2 回目の `join` は `E0305` use-after-move で静的に不可能）。 |
| `fn detach(move self)` | ハンドルを消費し、タスクを OS レベルでデタッチ（バックグラウンド自律実行へ移行）する。タスク終了時にスレッド資源と未消費の戻り値 `T` はランタイムトランポリン側で自動解放される。 |

- **未使用 `JoinHandle[T]` の誤破棄防止（`E0314`）**:
  もし `spawn worker(...)` を変数に束縛せず単なる式文として書いたときに一時オブジェクトの即座の `drop` で自動 `join` してしまうと、非同期のはずが直列同期実行になってしまいバグの温床となる。逆に暗黙デタッチすると意図せぬ孤児スレッドを生む。
  そのため、**`spawn` が返す右辺値 `JoinHandle[T]` を変数束縛・コレクション格納・関数引数渡し・`.join`・`.detach` のいずれも行わずに式文で直接破棄することはコンパイルエラー `E0314`** とする。バックグラウンド投げっぱなしを意図する場合は `(spawn bg_task(move rx)).detach` と明示する。
- **束縛済み `JoinHandle[T]` のスコープ脱出時自動 Join（構造化クリーンアップ）**:
  `let h = spawn ...` や `List[JoinHandle[T]]` に格納されたハンドルが、`.join` も `.detach` もされないままスコープを抜けた場合（早期 `return` 等を含む）、生成された `slc_drop_JoinHandle_T` は**自動的に対象スレッドを `pthread_join` し、戻り値 `T` が `NeedsDrop` であれば `slc_drop_<T>` で解放する**。これにより早期リターン時にもスレッドリークや LSan リークが一切発生しない。

### 3.3 構造化並行性 (`scope s { s.spawn ... }`)

`scope` 文は、ブロック内で起動したすべてのサブタスクがブロック終端 `}` に到達する前に完了することを静的に保証する**構造化並行スコープ**を導入する。

```silica
view LeftPlane of Canvas {
    palette
    mut left_pixels
}

view RightPlane of Canvas {
    palette
    mut right_pixels
}

fn render_left(mut v LeftPlane) { /* ... */ }
fn render_right(mut v RightPlane) { /* ... */ }

pub fn render_parallel(mut canvas Canvas) {
    scope s {
        s.spawn render_left(mut canvas as LeftPlane)
        s.spawn render_right(mut canvas as RightPlane)
    } // <-- 同期バリア: 両タスクの完了が保証され、以降 canvas 全体へ再びアクセス可能
}
```

- **構文**:
  - `scope Ident Block`（例: `scope s { ... }`）。
  - スコープハンドル `s` は第 2 級・非 `Copy`・移動不可の組み込み型 `Scope` を持つ。構造体/列挙型への格納（`E0301`）、関数からの返却、外側の非スコープ `spawn` へのキャプチャ（`E0310`）はすべてコンパイル時に禁止される。
- **`s.spawn` の機能と戻り値 `ScopedJoinHandle[R]`**:
  - `s.spawn callee(args...)` および `s.spawn(captures...) RetType? { ... }` の両方に対応する。
  - 戻り値は第 2 級 `Move` 型 `ScopedJoinHandle[R]`（`scope s` の外へ持ち出し不可）。`scope s` 内で `let v = h.join` を呼んで値 `R` を回収することも、`ScopedJoinHandle[void]` を束縛せず省略することもできる（`scope s` 終端バリアが全タスクを確実に join するため、`s.spawn` では `E0314` は発火しない）。
- **ライフタイム注釈なしでの 안전한借用共有規則**:
  1. **字句スコープ包摂規則（`E0316`）**: `s.spawn` に渡されるあらゆる借用（`[]T`, `mut []T`, `view`, 非 `Copy` 型の読み取り借用、`mut` 借用）のルート変数は、**`scope s` ブロックよりも外側の字句スコープ**で宣言されていなければならない。`scope s` の内部で宣言されたローカル変数を借用して `s.spawn` に渡すと `E0316` となる（値コピーまたは `move` 移転は `scope s` 内変数でも許可）。
  2. **並列借用期間と `view` 排他検査（`E0302`）**: `s.spawn` に渡された借用（読み取りパス集合 `reads` / 書き込みパス集合 `writes`）は、`scope s` ブロック全体が終了するまで `borrowck` の `activeBorrow` フレーム内で生存し続ける。したがって：
     - 同一の不変データ（`rom []u8`, `table Map[String, u32]`, 読み取り専用フィールド `palette`）は複数の `s.spawn` タスクから同時に安全に読み取れる（対象型が `Sync` であること）。
     - 同一構造体の**互いに素な変更可能 `view` やフィールド**（`mut canvas as LeftPlane` と `mut canvas as RightPlane`）は同時に別々の `s.spawn` へ渡せる。
     - 重複するパスへの `mut` + `mut` または `mut` + 読み取り借用は、既存の `borrowPathsOverlap` によって `E0302` でコンパイル時に確実に検出・拒否される。
     - `scope s` 内の `for` / `while` ループ内部で `s.spawn` に `mut` 借用を渡すことは、複数反復間で同一変更パスが同時エイリアスするため `E0302` / `E0316` で拒否される（不変借用はループ内 `s.spawn` でも安全に許可される）。

---

## 4. マルチチャネル多重化 (`select`)

### 4.1 構文と評価モデル

`select` は複数のチャネル送受信操作（および任意のタイムアウトまたは非ブロッキング `default:`）を同時に待ち受け、準備完了となったアームを **1 つだけ**実行する。Silica の `switch` と完全に統一された `case ...:` 構文をとり、**文としても値を返す式としても**使用できる。

```silica
select {
case frame_opt = frame_rx.recv:
    if let frame = frame_opt {
        present(move frame)
    } else {
        running = false
    }
case ok = stats_tx.send(cur_stats):
    if !ok {
        stats_enabled = false
    }
case ctrl_rx.recv:
    running = false
case after_ms(16):
    present_cached_frame()
}
```

各アーム（`SelectArm`）は以下の 4 種類のいずれかをとる（アーム数 0 の空 `select {}` は永久デッドロックとなるためコンパイルエラー `E0315`）。

1. **受信アーム**:
   - 束縛あり: `case ident = rx_expr.recv:` — `rx_expr` は `Receiver[T]` 型。`ident` はそのアームのブロックスコープ内で **`?T` 型**に不変束縛される（要素受信時は `some(v)`、チャネルがクローズ済みかつ空なら `none`）。
   - 束縛なし（破棄）: `case _ = rx_expr.recv:` または `case rx_expr.recv:` — 受信した `?T` を即座に破棄（`some(v)` で `T` が `NeedsDrop` なら自動 `drop`）してアーム本体を実行する。`Chan[void]` による完了通知チャネルに最適。
   - **閉じたチャネルの安全性**: Go では閉じたチャネルからゼロ値が返るため `ok` の確認漏れによる無限スピンバグが多発するが、Silica では `ident` が常に `?T` 型となるため、`if let` や `switch` でアンラップしない限り `T` として誤用できない。
2. **送信アーム**:
   - 束縛あり: `case ok = tx_expr.send(val_expr):` — `tx_expr` は `Sender[T]` 型。`ok` は `bool` 型（送信成功で `true`、`rx_count == 0` の下流切断で `false`）。
   - 束縛なし: `case tx_expr.send(val_expr):` — 戻り値 `bool` を無視してアーム本体を実行する。
   - 対象チャネルが明示的に `tx.close` されていた場合は単体 `tx.send` と同じく send-on-closed パニックとなる。
3. **モノトニック・タイムアウトアーム（最大 1 個）**:
   - `case after_ms(dur_expr):` / `case after_us(dur_expr):` / `case after_ns(dur_expr):`
   - `dur_expr` は `u64`（または非負の型なし整数リテラル）。OS の単調増加クロック（`CLOCK_MONOTONIC`）基準で指定時間内にどのチャネルアームも成立しなかった場合に選択される。
   - Go の `time.After(...)` と異なり、**ヒープチャネル割り当てもタイマースレッド生成も一切行わず**、待機コンテキストの `pthread_cond_timedwait` デッドラインとしてゼロアロケーションで実行される。
4. **非ブロッキング `default:` アーム（最大 1 個）**:
   - `default:` — ポーリング時点で即座に成立可能なチャネルアームが 1 つもない場合、ブロックせず即座に `default:` アームを実行する。
   - `default:` と `after_*` を同一 `select` 内に同時記述すると `after_*` が到達不能となるため、コンパイルエラー `E0315` とする。

- **式としての `select`**:
  `select` が値コンテキスト（`let x = select { ... }` や関数の末尾式）に置かれた場合、すべてのアームの末尾式は同一の型 `R`（非 `void`）を持たなければならない（`E0201`）。

### 4.2 `select` における評価順序と `Move` 送信値の所有権規則

`select` 実行時の式評価と `Move` 型の所有権は以下のように厳密に定義される。

1. **ヘッダ式の単一先行評価**: `select` に入ると、上から宣言順に各アームのチャネル式（`rx_expr`, `tx_expr`）、送信ペイロード式（`val_expr`）、およびタイムアウト時間式（`dur_expr`）が **ちょうど 1 回ずつ**評価され、スタック上の一時スロットに格納される。
2. **`Move` 送信引数の確定的消費と未選択時自動 `drop`**:
   - `case tx.send(move pkt):` のように送信アームに `move pkt`（または `Move` 型の右辺値式 `make_pkt()`）を渡した場合、`pkt` は `select` 突入時の先行評価で一時スロット `__sel_val_k` へムーブ（`slc_take_*`）され、**どのアームが選択された場合でも元の変数 `pkt` は消費済み（`defMoved = true`）**となる。
   - その送信アーム `k` が選択された場合、`__sel_val_k` の所有権がチャネルへ移転される。
   - **別のアーム（受信アーム・別送信アーム・`after_*`・`default:`）が選択された場合**、アーム本体の実行に入る直前に未選択送信スロット `__sel_val_k` に対して `slc_drop_<T>(&__sel_val_k)` が確定的に呼び出される。
   - これにより、実行経路によらず変数のムーブ状態が静的に一意に定まり、二重解放もメモリリークも絶対に発生しない。（送信失敗時に `pkt` の所有権を手元に残して回収したい場合は 2.4 節の `tx.try_send(move pkt)` を使用する。）

### 4.3 公平性（擬似乱数ポーリング順）と決定論的再現 (`SLC_SELECT_SEED`)

複数のチャネルアームが同時に準備完了している場合、記述順（上から順）で固定選択すると下位アームの飢餓（starvation）が発生する。

- ランタイムは各 OS スレッドの `thread_local` に軽量な 64-bit `xorshift64*` PRNG 状態を保持し、`select` の第 1 フェーズ（ポーリング検査）および待機登録時に $K$ 個のチャネルアーム配列に対してスタック上でインプレース **Fisher–Yates シャッフル**を実行する。これにより準備完了アームの中から一様擬似乱数で公平に 1 アームが選ばれる。
- **テスト再現性**: 環境変数 `SLC_SELECT_SEED=<u64>` が設定されている場合、各スレッドの PRNG シードは `SLC_SELECT_SEED ^ (thread_seq_id * 0x9E3779B97F4A7C15ULL)` で決定論的に初期化され、並行テストのスケジュール選択を再現可能にする。

### 4.4 時間・スリープ組み込みヘルパ (`time.*`)

`os.*` や `math.*` と並ぶ安全な組み込み名前空間として最小限の `time.*` ヘルパを提供する（`unsafe` 不要）。

- `time.mono_ns` (`u64`): 単調増加クロックの現在時刻（ナノ秒）を返す（0 引数括弧省略可）。
- `time.sleep_ms(ms u64)`, `time.sleep_us(us u64)`, `time.sleep_ns(ns u64)`: 指定時間だけ現在のスレッドをスリープさせる（`nanosleep` / Win32 `Sleep`）。

---

## 5. スレッド安全性と自動導出 `Send` / `Sync` 規則

Silica ではユーザが `impl Send for MyType` のようなトレイト実装ボイラープレートを手書きする必要はない。コンパイラがすべての型の構造から **`IsSend(T)`（スレッド間所有権移転・コピー可能）** と **`IsSync(T)`（`scope` 内での複数スレッド間不変借用共有可能）** を自動導出する。

### 5.1 型構造からの `Send` / `Sync` 自動導出表

| 型カテゴリ | 具体例 | `IsSend(T)` | `IsSync(T)` | スレッド境界越えの受け渡し方法 |
| :--- | :--- | :---: | :---: | :--- |
| プリミティブ・数値・論理 | `void`, `bool`, `u1`..`u64`, `i2`..`i64`, `usize`, `isize`, `f32`, `f64` | **Yes** | **Yes** | 値コピー (`Copy`) |
| 明示エンディアン・SIMD・`bitstruct` | `u16le`..`i64be`, `u8x16`..`f64x2`, `bitstruct` | **Yes** | **Yes** | 値コピー (`Copy`) |
| 文字列リテラルビュー・関数ポインタ | `Str`, `fn(...) R` | **Yes** | **Yes** | 値コピー (`Copy`、静的読み取り専用領域) |
| 所有文字列 | `String` | **Yes** | **Yes** | 明示的 `move`（ヒープバッファ所有権のゼロコピー移転） |
| 一意ヒープ所有・コレクション | `Own[E]`, `List[E]`, `Map[K, V]` | `E, K, V: Send` | `E, K, V: Sync` | 明示的 `move`（ポインタ/ヘッダのみのゼロコピー移転） |
| チャネルエンドポイント | `Sender[E]`, `Receiver[E]` | `E: Send` | `E: Send` | 明示的 `move`、または `.clone` して `move`（`scope` 内では不変借用共有も可） |
| タスクハンドル | `JoinHandle[R]` | `R: Send` | **No** | 明示的 `move` のみ（`join` は単一所有者消費） |
| 非ブロッキング結果型 | `TrySend[E]`, `TryRecv[E]` | `E: Send` | `E: Sync` | `E` が Move なら `move`、Copy なら値コピー |
| 固定長配列・タプル・オプショナル | `[N]E`, `(T1, T2, ...)`, `?E` | 全要素が `Send` | 全要素が `Sync` | `Copy` なら値コピー、`Move` なら明示的 `move` |
| 構造体 `struct S` / タグ付き `enum E` | ユーザ定義型 | 全フィールド / ペイロードが `Send` *(注)* | 全フィールド / ペイロードが `Sync` *(注)* | `Copy`（$\le 64$B かつ `@noncopy` なし）なら値コピー、それ以外は `move` |
| **第 2 級借用** | `[]E`, `mut []E`, `view V`, `Scope`, `ScopedJoinHandle[R]` | **No (`E0310`)** | `[]E`: `E: Sync`<br>`view`: 読み取り専用かつ対象が `Sync` | `Chan[T]` 格納・非スコープ `spawn` は **`E0310` で禁止**。`scope s { s.spawn ... }` 内でのみ字句包摂・排他規則のもとで借用可 |
| **生ポインタ** | `*const E`, `*mut E` | **No (`E0313`)** | **No (`E0313`)** | 安全コードでは **`E0313` で禁止**（5.3 節の `unsafe` / `@unsafe_send` を参照） |

> *(注)* 宣言属性によるオーバーライド：
> - `@nonsend`: OS スレッド固有の整数ハンドル（OpenGL コンテキスト ID 等）を保持する `struct` 宣言に付与すると、全フィールドがプリミティブであっても `IsSend = false, IsSync = false` となり、誤ったスレッド移動を `E0310` で防止できる。
> - `@unsafe_send`: C FFI のスレッド安全な不透明生ポインタ（`*mut AudioDevice` 等）をラップする `struct` 宣言に付与すると、作成者がスレッド安全性を監査した型として `IsSend = true, IsSync = true` として扱われる（5.3 節）。

### 5.2 第 2 級借用 (`[]T`, `mut []T`, `view`) のスレッド境界規則

スライス（`[]T`, `mut []T`）および `view` は背後メモリの所有権を持たず、ライフタイムパラメータも持たない第 2 級借用である。

1. `Chan[[]u8]`, `Chan[mut []u8]`, `Chan[CpuBus]` のようにチャネル要素型に第 2 級借用（またはそれを内包するタプル・`?T`）を指定すると **コンパイルエラー `E0310`** となる。
2. 非スコープ `spawn` の引数・キャプチャ・戻り値に第 2 級借用を使用すると **コンパイルエラー `E0310`** となる。
3. チャネル経由でバッファをゼロコピー転送したい場合は、`List[u8]` や `Own[FrameBuf]` のような第 1 級所有型を `move` で転送する（ヒープ実体は一切コピーされず、24 バイトまたは 8 バイトのヘッダのみが移動する）。一時的な並列読み書きには `scope s { s.spawn ... }` を使用する。

### 5.3 生ポインタ (`*const T`, `*mut T`) と `unsafe` 境界規則

生ポインタはエイリアスと寿命の静的保証を持たないため、安全コードでスレッド境界を越えることを禁止する（`E0313`）。

- `Chan[*mut u8]` のように生ポインタ直接型（または `@unsafe_send` のない生ポインタ内包構造体）をチャネル要素型に指定すると **`E0313`** となる。
- `spawn` / `s.spawn` に生ポインタを引数またはキャプチャとして渡すことは安全コードでは **`E0313`** となる。ただし以下の 2 通りの明示的エスケープハッチを認める：
  1. **呼び出し箇所での `unsafe` ブロック**: `unsafe { spawn ffi_worker(raw_ptr) }`（`E0308` と同じ明示的 `unsafe` 境界）。
  2. **ラッパー構造体宣言での `@unsafe_send`**:
     ```silica
     @repr(c)
     @unsafe_send
     struct SharedMmapRom {
         base *const u8
         size usize
     }
     ```
     宣言属性のみに `@` を許す Silica の原則に従い、生ポインタのスレッド安全性契約をラッパー構造体 1 箇所に閉じ込めて `Chan[SharedMmapRom]` や安全な `spawn` で扱えるようにする。

### 5.4 新規コンパイラ診断エラーコード一覧 (`E0310`〜`E0316`)

既存の所有権・借用エラーコード帯（`E0301`〜`E0308`）に連続して以下の診断コードを定義する。

| コード | 意味と発生条件 |
| :--- | :--- |
| `E0310` | **非 `Send` / 非 `Sync` 型のスレッド境界違反**: 第 2 級借用（`[]T`, `mut []T`, `view`, `Scope`, `ScopedJoinHandle[T]`）または `@nonsend` 型を `Chan[T]` 要素型、非スコープ `spawn` の引数/キャプチャ/戻り値、または `s.spawn` の非 `Sync` 共有借用に使用した場合。 |
| `E0311` | **スレッド間 `move` / 仮引数モード違反**: 非 `Copy`（`Move`）左辺値を `move` なしで `tx.send` / `tx.try_send` / `spawn(...)` に渡した場合、または非スコープ `spawn` で `mut` 仮引数もしくは非 `Copy` 借用仮引数を持つ関数を呼び出した場合。 |
| `E0312` | **暗黙キャプチャ違反**: インライン `spawn(captures...) { ... }` または `s.spawn(captures...) { ... }` ブロック内で、キャプチャリストに明示列挙されていない外側ローカル変数を参照した場合。 |
| `E0313` | **生ポインタの非 `unsafe` スレッド境界越え**: `*const T` / `*mut T`（または `@unsafe_send` を持たない生ポインタ内包型）を `Chan[T]` に指定したか、`unsafe` ブロック外で `spawn` / `s.spawn` に渡した場合。 |
| `E0314` | **未使用 `JoinHandle[T]` の暗黙破棄**: 非スコープ `spawn` の戻り値 `JoinHandle[T]` を変数束縛・格納・`.join`・`.detach` のいずれもせずに式文として破棄した場合。 |
| `E0315` | **不正な `select` 構造**: アームが空の `select {}`、`recv` / `send` / `after_*` 以外の式を持つ `case`、重複する `default:` または重複する `after_*`、あるいは非ブロッキング `default:` と到達不能な `after_*` の同時指定。 |
| `E0316` | **構造化スコープ `scope` の借用脱出違反**: `scope s { ... }` の内部で宣言されたローカル変数を借用して `s.spawn` に渡した場合、または `scope s` 内のループ内部で変更借用 `mut` を `s.spawn` に渡した場合。 |

---

## 6. 実践ドメインコード例

### 6.1 (a) ワーカープール / パイプライン処理（MPMC Fan-Out & RAII 自動クローズ Fan-In）

複数のワーカーが `job_rx.clone` で単一ジョブキューを共有し、計算結果を `res_tx.clone` で集約チャネルへ送る古典的 Go パターン。メインスレッドが自身の `res_tx` を `drop`（最後のワーカーへ `move`）しておくだけで、全ワーカー終了時に `res_rx` が自動的にクローズされ、`WaitGroup` なしで `for res in res_rx` が綺麗に終了する。

```silica
package pipeline

struct Job {
    id u32
    data List[u8]
}

struct JobResult {
    job_id u32
    worker_id u32
    fnv1a u64
}

fn hash_worker(worker_id u32, move job_rx Receiver[Job], move res_tx Sender[JobResult]) u32 {
    var processed u32 = 0
    for job in job_rx {
        var h u64 = 0xCBF29CE484222325
        for i in 0..<job.data.len {
            h = (h ^ job.data[i].u64) * 0x100000001B3
        }
        res_tx.send(JobResult{
            job_id: job.id,
            worker_id: worker_id,
            fnv1a: h,
        })
        processed += 1
    }
    processed
} // <-- 関数終了時に res_tx が自動 drop され tx_count が減算される

pub fn main() {
    let worker_count usize = 4
    let (job_tx, job_rx) = Chan[Job].with_cap(32)
    let (res_tx, res_rx) = Chan[JobResult].with_cap(32)

    var handles = List[JoinHandle[u32]].with_cap(worker_count)
    for w in 0..<worker_count {
        let wrx = if w + 1 < worker_count { job_rx.clone } else { move job_rx }
        let wtx = if w + 1 < worker_count { res_tx.clone } else { move res_tx }
        handles.push(spawn hash_worker(w.u32, move wrx, move wtx))
    }

    // 生産者タスク: 16 個のバッファ付きジョブをゼロコピー move で投入
    let producer = spawn(move job_tx) {
        for id in 0..<16 {
            var payload = List[u8].with_cap(64)
            for b in 0..<64 {
                payload.push(((id * 17 + b).u8))
            }
            job_tx.send(Job{id: id.u32, data: move payload})
        }
    } // <-- producer 終了時に job_tx が自動 drop -> 全ワーカーの `for job in job_rx` が順次終了

    // 全ワーカーが終了して全 res_tx が drop されると、このループも自動的に完了する
    var combined_xor u64 = 0
    for res in res_rx {
        combined_xor ^= res.fnv1a
    }

    producer.join
    var total_jobs u32 = 0
    while true {
        if let h = handles.pop {
            total_jobs += h.join
        } else {
            break
        }
    }

    total_jobs.u64.assert_eq(16)
    combined_xor.print_hex
}
```

### 6.2 (b) マルチスレッド・エミュレータコア（`Own[FrameBuf]` ゼロコピー三重バッファリングと `select` 制御）

92 KB のフレームバッファ（160×144 RGBA32）を毎フレーム `malloc`/`free` も `memcpy` もせず、3 枚の `Own[FrameBuf]` を `recycle_rx` と `frame_tx` の間で **8 バイトのポインタ所有権移転（`move`）のみで循環**させる。エミュレータスレッドは `select` で入力・ポーズ・シャットダウン信号を監視し、ポーズ中は `after_ms(16)` で CPU 使用率 0% で待機する。

*(注: Phase 1 にて `Own[T]` にゼロ初期化ヒープ確保 `Own[T].alloc` / `Own[T].new(val)` および一意非 NULL 保証に基づく安全な `.field` アクセスを併せて提供する。)*

```silica
package emu_mt

bitstruct Joypad : u8 {
    start  u1
    select_btn u1
    b      u1
    a      u1
    down   u1
    up     u1
    left   u1
    right  u1
}

struct FrameBuf {
    frame_no u64
    vblank_cycles u64
    rgba [23040]u32 // 160 * 144 pixels (92,160 bytes on heap via Own[FrameBuf])
}

enum EmuCtrl {
    Input(Joypad)
    SetPaused(bool)
    Shutdown
}

fn render_scanlines(mut fb Own[FrameBuf], pad Joypad, frame_no u64) {
    fb.frame_no = frame_no
    fb.vblank_cycles = frame_no * 70224
    let seed = (pad.raw.u32 << 8) | (frame_no.u32 & 0xFF)
    for i in 0..<23040 {
        fb.rgba[i] = 0xFF000000 | ((i.u32 ^ seed) & 0x00FFFFFF)
    }
}

fn cpu_ppu_thread(
    move ctrl_rx Receiver[EmuCtrl],
    move recycle_rx Receiver[Own[FrameBuf]],
    move frame_tx Sender[Own[FrameBuf]],
) u64 {
    var pad = Joypad{start: 0, select_btn: 0, b: 0, a: 0, down: 0, up: 0, left: 0, right: 0}
    var paused = false
    var running = true
    var frame_no u64 = 0

    while running {
        if paused {
            // ポーズ中: ビジーウェイトなしで制御コマンドまたは 16ms タイムアウトを待機
            select {
            case msg = ctrl_rx.recv:
                if let cmd = msg {
                    switch cmd {
                    case EmuCtrl.Input(p): pad = p
                    case EmuCtrl.SetPaused(p): paused = p
                    case EmuCtrl.Shutdown: running = false
                    }
                } else {
                    running = false
                }
            case after_ms(16):
            }
            continue
        }

        // 非ブロッキングで溜まっている入力・制御コマンドをすべて反映
        var drain_ctrl = true
        while drain_ctrl {
            select {
            case msg = ctrl_rx.recv:
                if let cmd = msg {
                    switch cmd {
                    case EmuCtrl.Input(p): pad = p
                    case EmuCtrl.SetPaused(p):
                        paused = p
                        drain_ctrl = false
                    case EmuCtrl.Shutdown:
                        running = false
                        drain_ctrl = false
                    }
                } else {
                    running = false
                    drain_ctrl = false
                }
            default:
                drain_ctrl = false
            }
        }
        if !running || paused {
            continue
        }

        // 空きフレームバッファまたは即時 Shutdown を select で待ち受け
        select {
        case buf_opt = recycle_rx.recv:
            if let buf = buf_opt {
                var fb = move buf
                frame_no += 1
                render_scanlines(mut fb, pad, frame_no)
                // ゼロコピー所有権移転 (データ競合は型システムにより不可能)
                if !frame_tx.send(move fb) {
                    running = false
                }
            } else {
                running = false
            }
        case msg = ctrl_rx.recv:
            if let cmd = msg {
                switch cmd {
                case EmuCtrl.Input(p): pad = p
                case EmuCtrl.SetPaused(p): paused = p
                case EmuCtrl.Shutdown: running = false
                }
            } else {
                running = false
            }
        }
    }
    frame_no
}

pub fn main() {
    let (ctrl_tx, ctrl_rx) = Chan[EmuCtrl].with_cap(16)
    let (recycle_tx, recycle_rx) = Chan[Own[FrameBuf]].with_cap(3)
    let (frame_tx, frame_rx) = Chan[Own[FrameBuf]].with_cap(3)

    // 起動時に 3 枚だけヒープ確保してリサイクルプールへ投入
    for _i in 0..<3 {
        recycle_tx.send(Own[FrameBuf].alloc)
    }

    let emu_handle = spawn cpu_ppu_thread(move ctrl_rx, move recycle_rx, move frame_tx)

    var pad = Joypad{start: 1, select_btn: 0, b: 0, a: 1, down: 0, up: 0, left: 0, right: 0}
    ctrl_tx.send(EmuCtrl.Input(pad))

    // UI プレゼンタ側: 5 フレーム受信して検査し、使用済みバッファをプールへ返却
    for expected in 1..=5 {
        if let frame = frame_rx.recv {
            frame.frame_no.assert_eq(expected.u64)
            recycle_tx.send(move frame)
        }
    }

    ctrl_tx.send(EmuCtrl.Shutdown)
    let rendered = emu_handle.join
    assert_true(rendered >= 5)
} // <-- 全チャネルとプール内の Own[FrameBuf] 3 枚が決定的に drop・解放される
```

### 6.3 (c) Flutter / Dart FFI バックグラウンドコアと非ブロッキング UI ポーリング

Flutter アプリケーションでは UI / Raster スレッドを決してブロックしてはならない。`@export(flutter)` で公開された関数群は不透明ハンドル `*mut EmuFfiHost` を介して、コマンド送信には `try_send`、60/120Hz `Ticker` からのフレーム取得には `try_recv` を使用し、`emu_host_destroy` では `Own[EmuFfiHost]` の決定的 `drop` によってバックグラウンドスレッドの安全な停止・`pthread_join`・全バッファ解放を一括で行う。

```silica
package flutter_emu

@repr(c)
pub struct AudioPreview {
    frames_rendered u64
    last_sample_l i16
    last_sample_r i16
    running u8
}

enum HostCmd {
    KeyMask(u8)
    Reset
    Stop
}

struct VideoFrame {
    seq u64
    pixels [23040]u32
}

struct EmuFfiHost {
    cmd_tx Sender[HostCmd]
    video_rx Receiver[Own[VideoFrame]]
    recycle_tx Sender[Own[VideoFrame]]
    worker JoinHandle[void]
    latest_seq u64
}

fn core_loop(
    move cmd_rx Receiver[HostCmd],
    move recycle_rx Receiver[Own[VideoFrame]],
    move video_tx Sender[Own[VideoFrame]],
) {
    var keys u8 = 0
    var seq u64 = 0
    var alive = true

    while alive {
        select {
        case msg = cmd_rx.recv:
            if let cmd = msg {
                switch cmd {
                case HostCmd.KeyMask(m): keys = m
                case HostCmd.Reset: seq = 0
                case HostCmd.Stop: alive = false
                }
            } else {
                alive = false
            }
        case after_ms(16):
            // 16ms 周期で空きバッファがあれば 1 フレーム生成して UI へ非ブロッキング送出
            switch recycle_rx.try_recv {
            case TryRecv.Item(buf):
                var frame = move buf
                seq += 1
                frame.seq = seq
                let color = 0xFF000000 | (keys.u32 << 16) | (seq.u32 & 0xFFFF)
                for i in 0..<23040 {
                    frame.pixels[i] = color
                }
                switch video_tx.try_send(move frame) {
                case TrySend.Sent:
                case TrySend.Full(_unused):
                case TrySend.Closed(_unused):
                    alive = false
                }
            case TryRecv.Empty:
            case TryRecv.Closed:
                alive = false
            }
        }
    }
}

@export(flutter)
pub fn emu_host_create() *mut EmuFfiHost {
    let (cmd_tx, cmd_rx) = Chan[HostCmd].with_cap(32)
    let (recycle_tx, recycle_rx) = Chan[Own[VideoFrame]].with_cap(3)
    let (video_tx, video_rx) = Chan[Own[VideoFrame]].with_cap(2)

    for _i in 0..<3 {
        recycle_tx.send(Own[VideoFrame].alloc)
    }

    let worker = spawn core_loop(move cmd_rx, move recycle_rx, move video_tx)
    let host = Own[EmuFfiHost].new(EmuFfiHost{
        cmd_tx: move cmd_tx,
        video_rx: move video_rx,
        recycle_tx: move recycle_tx,
        worker: move worker,
        latest_seq: 0,
    })
    Own.into_raw(move host) // *mut EmuFfiHost へ変換し FFI 境界へ所有権を貸し出す
}

@export(flutter)
pub fn emu_host_set_keys(host *mut EmuFfiHost, key_mask u8) bool {
    unsafe {
        host->cmd_tx.try_send(HostCmd.KeyMask(key_mask)).is_sent
    }
}

// Flutter UI Isolate から毎フレーム呼ばれる O(1) 非ブロッキングポーリング
// 新フレームが到着していれば out_rgba (23040 * 4 bytes) へ書き出して true を返す
@export(flutter)
pub fn emu_host_poll_frame(host *mut EmuFfiHost, out_rgba *mut u32) bool {
    unsafe {
        switch host->video_rx.try_recv {
        case TryRecv.Item(frame):
            host->latest_seq = frame.seq
            for i in 0..<23040 {
                out_rgba[i] = frame.pixels[i]
            }
            let _ = host->recycle_tx.try_send(move frame)
            true
        case TryRecv.Empty:
            false
        case TryRecv.Closed:
            false
        }
    }
}

@export(flutter)
pub fn emu_host_destroy(host *mut EmuFfiHost) {
    if host == bitcast(*mut EmuFfiHost, 0.usize) {
        return
    }
    unsafe {
        // Stop を通知してから Own[EmuFfiHost] を復元すると、スコープ終端の自動 drop により
        // worker.join -> 各チャネル drop -> 全 VideoFrame 解放が決定論的順序で完了する
        let _ = host->cmd_tx.try_send(HostCmd.Stop)
        let _owned = Own[EmuFfiHost].from_raw(host)
    }
}
```

---

## 7. コンパイラ・ランタイムアーキテクチャ (Stage 0, Stage 1, C23 / `--portable-c`)

### 7.1 文法拡張 (EBNF) と ASI / LL(1) パーサ整合性

既存の `docs/CONTRACTS.md` の EBNF に対し、キーワード `spawn`, `select`, `scope`（既存コードベース `self/`, `examples/`, `tests/` との識別子衝突は 0 件であることを検証済み）と以下の生成規則を追加する。`after_ms`, `after_us`, `after_ns` は `bits`, `asm`, `in`, `some` と同じく文脈依存識別子（`TokenIdent` / `TokKind.Ident`）として扱い、一般変数名を汚染しない。

```ebnf
// 型構文 (NamedType の組み込み解決として処理するため Type 構文自体の曖昧性はゼロ)
// Chan[T], Sender[T], Receiver[T], JoinHandle[T], ScopedJoinHandle[T], TrySend[T], TryRecv[T]

Stmt          := ... | ScopeStmt | ForInStmt
ScopeStmt     := "scope" same_line Ident Block

// Primary 式および Postfix 式への追加
PrimaryExpr   := ... | SpawnExpr | SelectExpr
PostfixStep   := ... | "." "spawn" same_line SpawnTail   // `s.spawn ...` (ScopedSpawnExpr)

SpawnExpr     := "spawn" same_line SpawnTail
SpawnTail     := Block                                   // 0 キャプチャ・void 戻り値: `spawn { ... }`
               | "(" CaptureList? ")" Type? Block        // 明示キャプチャブロック: `spawn(move tx, id) u64 { ... }`
               | Expr                                    // 呼び出し形式: `spawn worker(id, move rx)` (0引数省略 `spawn bg` 含む)

CaptureList   := CaptureItem ("," CaptureItem)* ","?
CaptureItem   := ("move" | "mut")? Ident                 // 非スコープ spawn での `mut` はチェッカで E0311

SelectExpr    := "select" "{" SelectArm* "}"
SelectArm     := "case" SelectClause ":" Stmt*
               | "default" ":" Stmt*
SelectClause  := ("after_ms" | "after_us" | "after_ns") "(" Expr ")"
               | (Ident | "_") "=" Expr                  // `rx.recv` または `tx.send(val)`
               | Expr                                    // `rx.recv` または `tx.send(val)`
```

**ASI および LL(1) 決定性の保証**:
1. `spawn` の直後トークンは同一行（`!tok.AfterNL`）であることを要求する（改行されていれば `E0101`）。直後トークンが `{` なら 0 キャプチャブロック、`(` ならキャプチャリスト付きブロック、それ以外なら呼び出し対象式として **1 トークン先読みのみで一意に分岐**できる。
2. `spawn(...)` の `)` 直後が `{`（改行後 `{` を含む）であれば戻り値型は `void`、それ以外なら `parseType()` を読んでから `{` を期待する（既存の `FnDecl` と完全同一アルゴリズム）。
3. `select` の `case` 直後は、`peek(0)` が `Ident` / `_` かつ `peek(1)` が `=`（`TokenEq`、複合代入ではない単一 `=`）なら束縛付き節、`peek(0)` が `"after_ms" | "after_us" | "after_ns"` かつ `peek(1)` が `(` ならタイムアウト節、それ以外なら単一式節として `peek(1)` のみで無曖昧に構文解析できる。

### 7.2 Stage 0 (`internal/*`) および Stage 1 (`self/*`) データ構造拡張

1. **型表現 (`internal/hir/types.go`, `self/types.slc`)**:
   - `TypeKind` / `TyKind` に `TypeChan`, `TypeSender`, `TypeReceiver`, `TypeJoinHandle`, `TypeScopedJoinHandle`, `TypeScope`, `TypeTrySend`, `TypeTryRecv` を追加する。
   - メモリレイアウト（LP64）:
     - `Sender[T]`, `Receiver[T]`, `JoinHandle[T]`, `ScopedJoinHandle[T]`: `SizeOf = 8`, `AlignOf = 8`, `IsCopy = false`, `NeedsDrop = true`（`ScopedJoinHandle[T]` は `IsSecondClass = true`）。
     - `Scope`: `SizeOf = 8`, `AlignOf = 8`, `IsCopy = false`, `IsSecondClass = true`。
   - `Program.IsSend(t)` および `Program.IsSync(t)`（`self/types.slc` では `send_cache List[u8]`, `sync_cache List[u8]` によるメモ化判定）を追加する。
2. **Flat-Arena AST / サイドテーブル (`self/ast.slc`, `self/checker.slc`)**:
   - `Map` バケット直接走査禁止規則を厳守し、特殊化されたチャネル要素型・タスクコンテキスト構造体は既存の `TypeId` 挿入順（`0..<prog.types.infos.len`）および合成タスクリスト `spawn_tasks List[SpawnTaskInfo]` の出現順で決定論的に収集する。
   - `stmt_aux` の `ForIn` 反復種別に `6 = chan_recv` を追加する。
   - インライン `spawn(captures...) RetType? { ... }` はチェッカ／HIR ローワリング段階で合成静的関数 `__slc_task_<fn_id>_<seq>` への呼び出しに正規化（desugar）する。これによりコード生成バックエンドは関数呼び出し形式とインラインブロック形式を単一のトランポリン機構で出力できる。

### 7.3 決定的 C23 / `--portable-c` ランタイムローワリング

#### (1) 条件付きヘッダ出力とリンクフラグ
- `CheckedProg.used_concurrency` が `false` のプログラムでは、`<pthread.h>` や並行ランタイム構造体を **1 行も出力せず**、リンカにも `-pthread` を渡さない。これにより `self/` の C 出力は `bootstrap/slc_boot.c` と 1 バイトの差異もなく一致し続ける。
- `used_concurrency == true` の場合：
  - POSIX 環境（Linux, macOS, Android, iOS）では `<pthread.h>`, `<time.h>` をインクルードし、実行ファイル／共有ライブラリ生成時（`!EmitAsm`）に `-pthread` フラグを追加する。アトミック操作は C23 と GCC `gnu11`（`--portable-c`）の双方で完全に同一動作するコンパイラ組み込み `__atomic_load_n` / `__atomic_fetch_add` / `__atomic_fetch_sub`（`__ATOMIC_ACQ_REL` / `__ATOMIC_SEQ_CST`）を使用する。
  - Windows（`_WIN32`、`--portable-c` でのクロスビルドや Flutter Windows 向け）では `SRWLOCK`, `CONDITION_VARIABLE`, `_beginthreadex`, `QueryPerformanceCounter` にマッピングする薄い `slc_mtx_t` / `slc_cond_t` 抽象レイヤへフォールバックする。

#### (2) チャネル構造体 `slc_chan_t` とリングバッファ / ランデブー設計

要素型ごとに巨大テンプレートコードを増殖させるのを防ぐため、コア待機キュー・リングバッファ制御は型消去された共通 `static` ランタイム関数（約 180 行）として 1 回だけ出力し、各具象型 `T` に対しては極小の型付きインラインラッパーと `slc_drop_Sender_<Mangle>` / `slc_drop_Receiver_<Mangle>` のみを生成する。

```c
typedef struct slc_select_ctx {
    slc_mtx_t  wakeup_mtx;   // 階層レベル 2 (常に末端ロック)
    slc_cond_t wakeup_cond;  // POSIX では CLOCK_MONOTONIC 属性付き
    int32_t    chosen_arm;   // -1: 未確定, >= 0: 成立アーム番号, -2: timeout, -3: panic_closed
    bool       done;
} slc_select_ctx_t;

typedef struct slc_waiter {
    struct slc_waiter* prev;
    struct slc_waiter* next;
    slc_select_ctx_t*  ctx;
    int32_t            arm_idx;
    void*              elem_ptr; // send 時は送信元 T*, recv 時は書き込み先 T*
    bool               ok_out;
    bool               enqueued;
} slc_waiter_t;

typedef struct slc_chan {
    slc_mtx_t     mtx;               // 階層レベル 1 (複数ロック時はアドレス昇順)
    size_t        elem_size;
    size_t        cap;               // 0 = ランデブー, >0 = リングバッファ容量
    size_t        len;
    size_t        head;
    size_t        tail;
    size_t        tx_count;          // 生存 Sender[T] 数
    size_t        rx_count;          // 生存 Receiver[T] 数
    bool          explicitly_closed; // tx.close が明示呼び出しされたか
    void        (*drop_elem)(void*); // NeedsDrop(T) なら &slc_drop_<T>, Copy/POD なら NULL
    slc_waiter_t* send_q_head;
    slc_waiter_t* send_q_tail;
    slc_waiter_t* recv_q_head;
    slc_waiter_t* recv_q_tail;
    alignas(16) uint8_t buf[];       // cap * elem_size バイトの単一連続アロケーション
} slc_chan_t;
```

- **ゼロアロケーション `thread_local` パーカー**: スレッドは同時に高々 1 つのブロッキング操作（`send` / `recv` / `select`）でしか停止しないため、`wakeup_mtx` と `wakeup_cond`（`CLOCK_MONOTONIC` 設定済み）は `SLC_THREAD_LOCAL` パーカーとしてスレッドあたり初回 1 回だけ初期化して再利用する。これにより毎回の送受信や `select` でのカーネル資源初期化コストとヒープ確保が **完全にゼロ** になる。
- **ゼロコピー所有権移転**: `Move` 値を `tx.send(move v)` するとき、呼び出し元ローカル変数は既存の `slc_take_<T>(&v)` によってゼロクリア（スコープ終端の `slc_drop_<T>` がスキップされる状態）された上で、そのバイト表現が `memcpy` でリングバッファ（または待機中受信者の `wr->elem_ptr` へ直接スタック間転送！）される。ヒープ上の `String` / `List` / `Map` / `Own` 本体メモリは 1 バイトもコピー・再確保されない。

#### (3) デッドロック・競合ゼロの `select` 2 階層ロックプロトコル

`select` が $K$ 個のアームを同時に扱う際、以下の **厳密な 2 階層ロック DAG** により、複数スレッドが逆順のチャネル組に対して同時に `select` を実行してもデッドロックと二重起床（double-claim）が数学的に発生しない。

1. **ロック階層規則**:
   - レベル 1: `slc_chan_t::mtx`。複数チャネルを同時にロックする場合は、必ず対象チャネルポインタ配列を **`(uintptr_t)ch` の昇順にソートし重複除去**してから順番にロックする。
   - レベル 2（末端ロック）: `slc_select_ctx_t::wakeup_mtx`。`ch->mtx` を保持したまま `wakeup_mtx` をロックすることは許可されるが、`wakeup_mtx` を保持したまま `ch->mtx` をロックすることは絶対にしない。
2. **実行アルゴリズム**:
   - **Step 1 (シャッフル & 高速ロック順序確定)**: スレッドローカル `xorshift64*` でアームインデックス順列 `perm[0..K-1]` を Fisher–Yates シャッフルする。全参加チャネル `ch` をアドレス昇順でロックする。
   - **Step 2 (即時成立検査)**: `perm` 順に各アームを検査し、即座に送受信可能（またはクローズ済み受信／`rx_count == 0` 送信）な最初のアームが見つかれば、その場でデータ転送を行って全チャネルをアンロックし、未選択送信アームの一時 `Move` 値を `slc_drop_*` して該当アームへ分岐する。
   - **Step 3 (`default:` 分岐または待機キュー登録)**: 即時成立アームがなく `default:` があれば全チャネルをアンロックして `default:` へ進む。なければスレッドローカルの `ctx`（`chosen_arm = -1, done = false`）を参照するスタック上の `slc_waiter_t nodes[K]` を各チャネルの `send_q` / `recv_q` に連結してから全チャネルをアンロックする。
   - **Step 4 (スリープと単一勝者確定)**: `ctx.wakeup_mtx` をロックし、`!ctx.done` の間 `pthread_cond_wait`（`after_*` がある場合は `CLOCK_MONOTONIC` 絶対時刻に対する `pthread_cond_timedwait`）でスリープする。別スレッドがチャネル操作を行う際は `ch->mtx` → `w->ctx->wakeup_mtx` の順でロックし、`chosen_arm == -1` のときのみ勝者権を獲得して `chosen_arm = w->arm_idx` の書き込みと要素直接コピーをアトミックに行うため、**2 つのチャネルが同時刻に発火しても高々 1 アームしか絶対に成立しない**。タイムアウト起床時に `chosen_arm == -1` であれば `chosen_arm = SLC_SEL_TIMEOUT` を確定する。
   - **Step 5 (待機ノード解除とクリーンアップ)**: 再び参加チャネルをアドレス昇順でロックし、残存している `nodes[i]`（`enqueued == true`）を双方向リストから O(1) で外してアンロックする。未選択送信アームの一時 `Move` 値をすべて `slc_drop_*` した後、`chosen_arm` に対応するアーム本体を実行する。

#### (4) `spawn` と `scope` の C ローワリング

- **非スコープ `spawn`**:
  呼び出しシグネチャごとにコンテキスト構造体 `__slc_spawn_arg_<id>`（引数 + 戻り値格納スロット `ret` + 同期ミューテックス/完了フラグ + `ref_count` 2）を `malloc` し、`pthread_create` でトランポリンを起動する。
  - `h.join` 呼び出し時：`pthread_join` で完了を待ち、`ret` をムーブアウトしてコンテキストを `free` する。
  - `h.detach` 呼び出し時：`pthread_detach` を呼び、`ref_count` をアトミックに `-1` する。トランポリン側も終了時に未消費 `ret` を `slc_drop_<R>` して `ref_count` を `-1` し、`0` に達した側がコンテキストを `free` する。
- **構造化 `scope s`**:
  スタック上に `slc_scope_t __scope_s = { .head = NULL }` を配置する。`s.spawn` ごとにタスクノードを `__scope_s.head` リストへ積み、`scope s` のブロック脱出時（通常終端・`return`・`break`・`continue` すべてを含むスコープクリーンアップフック）に全ノードを逆順 `pthread_join` してから外側スコープへ抜ける。

### 7.4 デバッグビルド実行時検査と Sanitizer 適合性

1. **`file:line` 付き決定的パニック**:
   コードジェネレータは `tx.send(...)` および `tx.close` の呼び出し箇所のソースファイル名と行番号（`Span` から解決）をランタイム関数 `slc_chan_send(..., "src/emu.slc", 142)` / `slc_chan_close(..., "src/emu.slc", 155)` に渡す。
   - 明示クローズ済みチャネルへの `send`: `silica panic at src/emu.slc:142: send on explicitly closed channel` を `stderr` に出力し終了コード `1`（または `SLC_ABORT_ON_PANIC=1` 時は `abort()`）で停止する。
   - 二重 `close`: `silica panic at src/emu.slc:155: close of already closed channel` を出力して停止する。
2. **全タスク休眠デッドロック即時検出器（`-O0` / `-DSLC_DEBUG` かつ `!defined(SLC_SHARED_LIB)`）**:
   デバッグビルドのスタンドアロン実行ファイルでは、プロセス内の生存スレッド数 `slc_live_threads` と、タイムアウトなしチャネル待機（`send` / `recv` / `after_*` なし `select` / `join`）でブロック中のスレッド数 `slc_parked_threads` をグローバルロック下で追跡する。
   最後の稼働スレッドがタイムアウトなし待機に入ろうとして `slc_parked_threads == slc_live_threads` が成立した瞬間、CI や `slc run` を永久ハングさせる代わりに、全停止スレッドの待機位置（`file:line` と操作種別）をダンプして即座に異常終了する：
   `silica fatal error: all 3 tasks are asleep - deadlock! (last blocked at main.slc:48 in rx.recv)`
   ※ `--shared`（`-DSLC_SHARED_LIB`、Flutter FFI 等）では外部ホストスレッド（Dart VM 等）からいつでもチャネル操作が入るため、この全体デッドロック判定は自動的に無効化される。
3. **ASan / LSan / TSan / UBSan 完全クリーン保証**:
   ロックフリーの危ういスピンやデータ競合を伴う「良性レース（benign race）」を一切用いず、すべての共有状態遷移を POSIX ミューテックスまたは `__atomic_*` の正規 happens-before 関係で構成する。これにより `clang -std=c23 -fsanitize=thread,undefined`（TSan + UBSan）および `-fsanitize=address,undefined`（ASan + LSan + UBSan）の双方で警告・リーク・競合ゼロを保証する。

---

## 8. 段階的実装ロードマップ (Phased Implementation Roadmap)

### Phase 1: コアチャネル・タスク生成・`Own[T]` 補完（Stage 0 `internal/*`）
1. **字句・構文解析**: `TokenSpawn` の追加、`spawn callee(args...)` および `spawn(captures...) RetType? { ... }` の AST 構築。
2. **型・チェッカ (`internal/hir`)**:
   - `Chan[T].new` / `Chan[T].with_cap(n)`、`Sender[T]`（`send`, `try_send`, `close`, `clone`, `is_closed`, `len`, `cap`）、`Receiver[T]`（`recv`, `try_recv`, `clone`, `is_closed`, `len`, `cap`）、`JoinHandle[T]`（`join`, `detach`）、`TrySend[T]`、`TryRecv[T]`、`time.*` の型解決。
   - `Own[T].new(val)` / `Own[T].alloc` / `Own.into_raw` / `Own[T].from_raw` および `Own[Struct]` の安全な `.field` アクセス補完。
   - `IsSend(T)` 自動導出、`@unsafe_send` / `@nonsend` 属性処理。
3. **借用チェッカ (`internal/borrowck`)**: `E0310`〜`E0314` の静的検査と `JoinHandle[T]` / `Sender[T]` / `Receiver[T]` の Move・`drop` 追跡。
4. **C23 / `--portable-c` コード生成 (`internal/codegen`)**: `slc_chan_t` リングバッファ＋ランデブーランタイム、`pthread_create` トランポリン、`-pthread` 自動リンク、Send-on-Closed / Double-Close パニック検査、ASan/LSan/TSan E2E テストスイート。

### Phase 2: `select` 多重化・`for v in rx`・構造化並行性 `scope`（Stage 0 `internal/*`）
1. **字句・構文解析**: `TokenSelect`, `TokenScope`、`SelectExpr`（`recv`, `send`, `after_ms`/`after_us`/`after_ns`, `default:`）、`ScopeStmt`（`scope s { s.spawn ... }`）のパーサ実装。
2. **チェッカ・借用チェッカ**:
   - `Receiver[T]` に対する `for v in rx` / `for i, v in rx`（要素 Move 所有権束縛）。
   - `select` の型検査、未選択 `Move` 送信引数の確定的消費規則、`E0315` 診断。
   - `scope s` の字句スコープ包摂検査（`E0316`）と、既存の `view` 分割借用（`E0302`）を用いた並列変更可能 `view` / スライス共有の有効化。
3. **ランタイム拡張**: アドレス昇順ロック＋2 階層ロック DAG によるゼロアロケーション `slc_select`、`xorshift64*` Fisher–Yates 公平シャッフル（`SLC_SELECT_SEED` 対応）、および `-DSLC_DEBUG` 全タスク休眠デッドロック検出器。

### Phase 3: Stage 1 自己ホストコンパイラ（`self/`）完全パリティと固定点検証
1. **`self/token.slc`, `self/ast.slc`, `self/parser.slc`**: Flat-Arena プール上への `Spawn`, `Select`, `Scope` ノード群の移植。
2. **`self/types.slc`, `self/checker.slc`（および Stage 2 `self/borrowck.slc`）**: チャネル/タスク型アリーナ登録、`send_cache` / `sync_cache`、`ResKind.ChanOp` / `ResKind.TaskOp` / `ResKind.TimeOp` サイドテーブル解決と `E0310`〜`E0316` 診断の移植。
3. **`self/codegen.slc`, `self/main.slc`**: 決定論的 C23 / `--portable-c` 並行ランタイム出力と `-pthread` リンク制御の移植。
4. **ブートストラップ・固定点検証**:
   - `self/` 自身のコンパイルで `used_concurrency == false` により `s1_port.c == s2_port.c == bootstrap/slc_boot.c`（`diff == 0`）を維持することを検証。
   - ブートストラップ済み `bin/slc2` を用いてワーカープール・マルチスレッドエミュレータ等の並行 E2E テストをビルド・実行し、Clang / GCC 双方および TSan / ASan 下で完全パスすることを検証。

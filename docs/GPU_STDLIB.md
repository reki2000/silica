# Silica GPU 標準ライブラリ設計仕様書 (`std.gpu`)

> 本書のコード例は旧構文（`switch` / `default:` / `while` / `?T` / `if let` / `a[lo:hi]`）で書かれている。現行の構文は [GRAMMAR.md](GRAMMAR.md) を参照。

本ドキュメントは、システム・エミュレータ記述言語 **Silica** (`.slc`) 向けの標準 GPU コンピュート＆レンダリングライブラリ **`std.gpu`** (`import std.gpu`) の設計仕様を定義する。

**Wasm WebGPU (`wasm32-webgpu`)**、**Native GPU バックエンド (`wgpu-native` / Dawn `webgpu.h` 経由の Vulkan / Metal / Direct3D 12)**、および **Flutter / Dart FFI (`@export(flutter)`)** を単一のイディオマティックな Silica コードベースで統合し、CPU↔GPU↔Display 間の**不要なメモリコピー・シリアライズ・毎フレーム動的割り当てを物理的下限（ゼロ無駄転送）まで削減**することを中核目標とする。

---

## 0. レイヤ境界とビルド要件（2026-12 更新）

外部ネイティブ GPU SDK・OS フレームワーク・UI プラグインへのリンク要否を基準に、責務を 3 層に分離する。

1. **言語コア（外部依存ゼロ）**:
   - `@repr(c)`, `@gpu_layout(storage | uniform)` + コンパイル時検証 (`E0501`)、`bitstruct`、SIMD、`size_of(T)`、`offset_of(T, field)`
   - 第2級スライス (`[]T` / `mut []T`)、`unsafe { slice_from_raw(ptr, count) }`、`@drop(c_fn)`、`@inline(always | never)`
   - `slc bindgen --wgsl` / `--flutter`
2. **`std.gpu`（標準ライブラリ・外部ネイティブ依存ゼロ）**:
   - バックエンド非依存のメモリ引き渡し部品：`gpu.MappedRing[T]` / `gpu.MappedLease[T]` / `gpu.MappedParamRing[T]`（Vulkan `vkMapMemory`・Metal `[MTLBuffer contents]`・Wasm 線形メモリ・Dart FFI の生ポインタをそのまま借用検査付きでラップ）、`gpu.DirtyPages`、`gpu.CmdTape`、および共通値型。
   - ブラウザ向け `--target=wasm32-webgpu` の薄いコマンドテープ＋ゼロアロケーション `.webgpu.mjs` ブリッジ（外部バイナリ依存ゼロ）。
   - ※ 既存の `Device` / `Buffer` / `Ring` / `ParamRing` / `ReadbackRing` / `--gpu=wgpu` フックは検証・互換用に残すが、ネイティブ側の実 GPU API 層は外部パッケージ側で実装する方針とする。
3. **外部ライブラリ / ホスト・プラグイン層**:
   - ネイティブ GPU バインディング：`silica-vulkan`、`silica-metal`、`silica-d3d12`、必要に応じ `silica-wgpu`
   - Flutter 外部テクスチャ連携（`TextureRegistry`: `IOSurface`/`MTLTexture`, `AHardwareBuffer`/`VkImage`, D3D12 共有テクスチャ）、SwapChain / ウィンドウ / 入力

### ビルド・ツールチェイン要件（CI / `mp-build-tools` 向け）

- **ネイティブビルド（Linux / macOS / Windows）**: 標準の C23 ツールチェイン（`clang`）のみで完結し、`wgpu-native` の事前導入は**不要**（外部 `wgpu` ラッパを明示的に使う場合のみ `--gpu=wgpu` + `WGPU_NATIVE_DIR` を指定）。
- **Wasm WebGPU ビルド（`--target=wasm32-webgpu`）**: `.wasm` リンクには `clang --target=wasm32` と `wasm-ld`（`lld`）が必要。`--emit-c` / `--emit-asm` および `.webgpu.mjs` 出力は `clang` 単体で動作する。

### リングバッファの契約（オーバーフロー・フレーム同期・オフセット）

- **オーバーフローは `Option`（`none`）で返却**: 容量不足・乗算オーバーフロー・スロット枯渇時にプロセスを終了（`assert_true` / abort）しない。Flutter 等の組み込みホストでも安全にエラー回復できる。
  - `MappedRing[T].alloc(count) -> ?MappedLease[T]`
  - `MappedParamRing[T].push(val) -> ?u32`
  - `Ring[T].alloc(count) -> ?Lease[T]` / `Ring[T].push_slice(src) -> ?Span[T]`
  - `ParamRing[T].push(val) -> ?u32`
- **`next_frame()` の GPU 同期はホスト責務**: `next_frame()` は CPU 側のフレームインデックスを進めて `cursor` を 0 に戻すだけで、**GPU が次のフレーム領域を使い終わったかは検証しない**。再利用前にフェンス / タイムラインセマフォ / コマンド完了待ちで同期を取るのはホスト側の責任である。
- **オフセットはフレーム内相対値**: `MappedLease[T].elem_offset`、`MappedLease[T].byte_offset`、および `MappedParamRing[T].push` が返す `?u32` は**現在のフレームスロット先頭からの相対オフセット**である。複数フレームを 1 つのバッファに連続配置して `base` からの絶対位置を参照する場合は、`ring.frame_byte_offset + lease.byte_offset` のように `frame_byte_offset` を加算すること。

---

## 目次

1. [背景と現状分析: `fnesemu/packages/mp_compute` の解剖](#1-背景と現状分析-fnesemupackagesmp_compute-の解剖)
   - 1.1 `mp_compute` が解決している実戦的ワークロード
   - 1.2 現行パイプラインにおける 7 つのメモリ転送・オーバーヘッド境界
   - 1.3 `fnesemu/mp_compute` vs Silica `std.gpu` 比較サマリ
2. [ゼロ無駄メモリ転送アーキテクチャと所有権モデル](#2-ゼロ無駄メモリ転送アーキテクチャと所有権モデル)
   - 2.1 共有メモリレイアウト契約 (`@repr(c)`, `@gpu_layout`, `bitstruct`, SIMD)
   - 2.2 第2級借用 (`mut []T`, `[]T`) と `move` 所有権によるゼロコスト・マップ安全性
   - 2.3 CPU → GPU アップロードのターゲット別最短経路 (UMA / Discrete / Wasm)
   - 2.4 GPU → Display ゼロリードバック画面提示と Flutter External Texture 連携
   - 2.5 ダーティページ追跡 (`gpu.DirtyPages`) と非同期リードバックリング (`gpu.ReadbackRing[T]`)
3. [`std.gpu` パブリック API 仕様](#3-stdgpu-パブリック-api-仕様)
   - 3.1 デバイス初期化・アダプタ列挙
   - 3.2 型付きバッファ・フレームリング・ダーティページ管理
   - 3.3 テクスチャ・サンプラ・サーフェス
   - 3.4 シェーダ・バインドレイアウト・パイプライン・`KernelSet`
   - 3.5 バッチコマンドエンコーダと `..` カスケードパス API
   - 3.6 非同期リードバックと Wasm シングルスレッド非ブロッキング統合
   - 3.7 メトリクス・GPU タイムスタンプ計測・`--debug` 検証レイヤ連携
4. [実践 Silica コード例](#4-実践-silica-コード例)
   - 4.1 エミュレータ GPU コンピュートパイプライン（ゼロリードバック提示 + ヘッドレス検証）
   - 4.2 フレームリング・ゼロコピーアップロードとコンパイル時安全性 (`E0301` / `E0302` / `E0305`)
   - 4.3 Wasm WebGPU ビルドとゼロアロケーション JS ホストブリッジ + Flutter FFI 連携
5. [コンパイラ・ランタイム実装アーキテクチャとロードマップ](#5-コンパイラランタイム実装アーキテクチャとロードマップ)
   - 5.1 コンパイラパイプライン拡張 (`Stage 0` & `self/`) と固定点決定論
   - 5.2 C23 / `--portable-c` / Wasm コマンドテープ ABI と決定的 `drop`
   - 5.3 段階的実装ロードマップ

---

## 1. 背景と現状分析: `fnesemu/packages/mp_compute` の解剖

### 1.1 `mp_compute` が解決している実戦的ワークロード

`fnesemu` の `packages/mp_compute` およびその呼び出し元（PS2 `GsCompute`、Dreamcast `DcCompute`、PSP `GeCompute`、GameCube `GxCompute`、N64 `RdpCompute`）の実装精査から、エミュレータ GPU コンピュートバックエンドに求められる本質的な機能要件は以下の 6 点に集約される。

1. **単一 WGSL モジュール・複数エントリポイント共有モデル**:
   `GsCompute` の `['setup', 'raster', 'pre', 'copy', 'bin', 'display']`（6 カーネル）や `GeCompute` の `['raster', 'copy']`（2 カーネル）のように、同一 `@group(0)` の VRAM・プリミティブ・タイルビン・CLUT バッファ群を複数のコンピュートエントリポイントで共有する。
2. **動的オフセット付き Uniform パラメータブロック (`params`)**:
   1 回の `ComputePass` 内で最大数千〜数万ディスパッチ（`GsCompute` では `_maxSteps = 65536`, `paramStride = 256`）を連続発行する際、バインドグループを再生成せず動的オフセット `k * paramStride` のみで各ディスパッチ固有のパラメータを参照する。
3. **パイプライン LRU キャッシュ**:
   コアのリセットやステートロード時に同一 WGSL + バインディング構成の `WGPUBindGroupLayout` / `WGPUComputePipeline` 再コンパイルを回避する（バッファ実体とリードバック状態のみ新規確保）。
4. **チャンク分割・非同期オーバーラップ投入 (`wait: false`)**:
   `GsCompute` が `chunkSteps = 64` ステップごとに `wait: false` で投入するように、CPU 側のエミュレーション進行と GPU 側のラスタライズを並列進行させる。
5. **ページ単位の VRAM コヒーレンシ管理と 2 段階非同期リードバック (`prefetch` → `fetching` → `read`)**:
   ゲスト VRAM を GPU 常駐としつつ、ゲスト CPU への `LOCAL -> HOST` 転送や `gpuNewer` ページ参照時のみダーティページ範囲をリードバックする。特にブラウザ WebGPU ではメインスレッドでのブロッキング待機が不可能なため、`mapAsync` Promise の完了をフレーム境界等で非同期に待ち合わせる。
6. **軽量プロファイリングと切り分け診断**:
   パス内 GPU タイムスタンプ（`TimestampQueryInsidePasses`）によるエントリポイント別合計時間・最重ディスパッチ上位 10 件の計測（`MPC_PROFILE=1`）、特定カーネルのスキップ（`MPC_SKIP`）、アップロード／リードバックバイト数・待機時間のフレーム単位集計（`takeMetrics()`）。

### 1.2 現行パイプラインにおける 7 つのメモリ転送・オーバーヘッド境界

`mp_compute` は Dart + C シム + `dart:js_interop` という言語境界の制約下で極めて巧みに設計されているが、言語・ランタイム境界に起因して **1 フレームあたり最大 5〜7 回のメモリコピー／シリアライズと余分な GPU サブミット**が発生している。

```mermaid
flowchart LR
    subgraph Current["現行 fnesemu / mp_compute (1フレーム最大 6〜7 コピー + GPU逆流)"]
        A1["CPU 状態/頂点"] -->|"Copy 1: 手動 word 詰め"| A2["Dart Uint32List / Float32List"]
        A2 -->|"Copy 2: mpc_write Block memcpy (Native)\nまたは data.toJS コピー (Wasm)"| A3["C Worker Queue / JS TypedArray"]
        A3 -->|"Copy 3: wgpuQueueWriteBuffer"| A4["wgpu StagingBelt / IPC 共有メモリ"]
        A4 -->|"DMA (UMA でも発生)"| A5["GPU Storage Buffer (VRAM/Snap)"]
        A5 -->|"Copy 5: 別 Encoder copyBufferToBuffer"| A6["GPU MapRead Buffer"]
        A6 -->|"Copy 6: memcpy / toDart+setRange"| A7["CPU Pixels Uint32List"]
        A7 -->|"Copy 7: decodeImageFromPixels 再転送!"| A8["Flutter ui.Image / Browser GPU Texture"]
    end
```

各境界の具体的な発生箇所と原因は以下の通りである。

| # | 発生箇所 (`fnesemu` 実装) | 発生している無駄と根本原因 | Silica `std.gpu` での解消策 |
| :-: | :--- | :--- | :--- |
| **1** | `gs_compute.dart`, `dc_compute.dart`, `ge_compute.dart` (`_prims`, `_data`, `_params`) | Dart に `@repr(c)` 値構造体スライスがないため、`Uint32List` と `Float32List.view` を二重エイリアスして 1 フィールドずつ手動ワード詰め。数十 MiB の Dart ヒープ配列が常駐。 | `@repr(c)` + `@gpu_layout` `struct` / `bitstruct` をマップ済み `mut []T` スライスへ**直接代入（シリアライズ 0 回）**。 |
| **2** | `mp_compute.c` (`mpc_write`: L1013, `mpc_run`: L1126) | 呼び出し側が直後に配列を再利用するため、C シムが `Block` を確保しワーカースレッド向けに全入力を **`memcpy`**。 | トリプルバッファ型 `gpu.Ring[T]` に呼び出し側が直接書き込み。非同期投入時も `WGPUCommandBuffer` ハンドル（8B）のみ転送し**ペイロードコピー 0 回**。 |
| **3** | `mp_compute.c` (`wgpuQueueWriteBuffer`: L552, L1063) | `wgpuQueueWriteBuffer` が内部 `StagingBelt` へ再度 **`memcpy`**。Apple Silicon やモバイル SoC 等の統合メモリ (UMA) でも CPU→Block→Staging→Storage の **3 重コピー**が発生。 | **UMA**: `MAP_WRITE \| STORAGE` 永続マップへ直書き（**0 コピー**）。**Discrete**: 永続マップ `HOST_VISIBLE` リングへ直書き + 単一 DMA（**CPU コピー 0 回**）。 |
| **4** | `device_web.dart` (`write`: L403, `run`: L438, `program`: L184) | `dart2wasm` ヒープから `data.toJS` への変換コピー、ディスパッチ毎の `[(k * paramStride).toJS].toJS` JS 配列確保と文字列リフレクション呼び出し、シェーダ全文の `jsonEncode` キー生成。 | キャッシュ済み `Uint8Array(wasm.memory.buffer)` に対する 5 引数 `queue.writeBuffer` + 5 引数 `setBindGroup` + **コマンドテープ一括 FFI (`O(1)` 境界越え、毎フレーム JS 確保 0 回)**。 |
| **5** | `mp_compute.c` (`copy_to_readback`: L1153), `device_web.dart` (`prefetch`: L479) | `prefetch` がコンピュート本体と**別の `CommandEncoder`** を生成して単発 `queue.submit` を追加発行。 | 画面提示時は**リードバック自体を廃止**。リードバック必要時も同一 `gpu.Encoder` 内に `copy_to_readback` を統合し `submit` を 1 回に集約。 |
| **6** | `mp_compute.c` (`copy_mapped`: L575), `device_web.dart` (`read`: L512) | マップ済みバッファから呼び出し側 `Uint32List` へ `memcpy`（Web では `range.toDart` + `target.setRange` の 2 重コピー）。 | Native: `MappedRead[T].slice` (`[]T`) が `getConstMappedRange` ポインタを第2級借用として**直接参照（コピー 0 回）**。Wasm: JS ブリッジが Wasm 線形メモリスロットへ 1 回で直接展開。 |
| **7** | `gs_compute.dart` (`takeDisplay`: L353) → `ticker_image.dart` → `ui.decodeImageFromPixels` | GPU 上の `_display` シェーダで既に RGBA ピクセルが完成しているにもかかわらず、CPU に引き戻してから `decodeImageFromPixels` で毎フレーム新規 `ui.Image` テクスチャを生成し**同じ GPU へ逆流再アップロード**（+1 フレームの表示遅延）。 | `enc.present_buffer` / `enc.present_texture` により GPU 上で直接 **WebGPU `<canvas>` / Native `WGPUSurface` / Flutter External Texture (`IOSurface` / `AHardwareBuffer` / `DXGI`)** へ描画（**CPU 往復 0 バイト**）。 |

### 1.3 `fnesemu/mp_compute` vs Silica `std.gpu` 比較サマリ

| 比較項目 | `fnesemu/packages/mp_compute` (Dart + C + JS) | Silica `std.gpu` (`.slc`) |
| :--- | :--- | :--- |
| **初期化＋パイプライン定義行数** | Dart ラッパ + C シム + JS 相互運用で計 ~2,300 行、利用側も手動オフセット定数群が必要 | `..` カスケード記述子 + `KernelSet` により **15〜25 行** |
| **CPU データのシリアライズ** | `Uint32List` / `Float32List.view` への手動ワード詰め | `@repr(c)` `@gpu_layout` `struct` & `bitstruct` の直接スライス書き込み（**ゼロパッキング**） |
| **1フレーム CPU アップロードコピー数 (Native UMA)** | **3 回** (Dart List → C `Block` → `wgpu` Staging → GPU Buffer) | **0 回** (永続マップ UMA リングへの CPU 直接ストア) |
| **1フレーム CPU アップロードコピー数 (Native Discrete)** | **2 回** の CPU `memcpy` + 1 回の PCIe DMA | **0 回** の CPU `memcpy` + **1 回** のバッチ PCIe DMA（ReBAR 時は DMA すら不要） |
| **1フレームアップロードコピー数 & JS 確保 (Wasm WebGPU)** | `toJS` コピー + ディスパッチ数比例の JS 配列生成 (`O(N)` FFI 呼び出し) | **物理下限の 1 IPC コピーのみ** (`wasm.memory.buffer` 直接参照)、**JS 動的確保 0 回**、**`O(1)` FFI 呼び出し** |
| **画面提示 (Compute → Display)** | GPU → MapRead → CPU `memcpy` → `decodeImageFromPixels` → GPU テクスチャ再転送 (**3〜4 コピー + 1F 遅延**) | GPU 内 Blit/Render Pass → Canvas / `WGPUSurface` / Flutter `Texture` (**0 コピー・0 リードバック・同フレーム提示**) |
| **バッファ・マップポインタの安全性** | 実行時境界チェックのみ、オフセット計算ミスや unmap 忘れは実行時例外 | **コンパイル時検証**: `@gpu_layout` (`E0501`)、第2級借用 `mut []T` 脱出阻止 (`E0301`/`E0302`)、`move` 二重使用阻止 (`E0305`)、決定的 `drop` |
| **リソース解放 (RAII)** | 手動 `dispose()` / `close()` 必須 | スコープ脱出時の決定的 `slc_drop_*` により **GPU ハンドルリークゼロ** |
| **バインディング表現力** | `@group(0)` バッファのみ（最大 16 個、`params` 1 個まで、テクスチャ不可） | `KernelSet` 簡易モードに加え、複数 BindGroup、Storage/Sampled Texture、Sampler、Render/Blit Pass、Indirect Dispatch を完全サポート |

---

## 2. ゼロ無駄メモリ転送アーキテクチャと所有権モデル

```mermaid
flowchart TD
    subgraph SilicaCPU["Silica コア (@repr(c) struct / bitstruct / SIMD)"]
        S["let out = lease.slice  // mut []GsPrim (第2級借用)"]
    end

    S -->|"Native UMA (Apple Silicon / Mobile SoC / iGPU)"| UMA["MAP_WRITE | STORAGE 永続マップ GPU メモリ\n(CPU コピー 0 回 / DMA 0 回)"]
    S -->|"Native Discrete GPU (Vulkan / D3D12)"| DGPU["ReBAR 直書き または 永続マップ HOST_VISIBLE リング\n(CPU コピー 0 回 + 単一バッチ PCIe DMA)"]
    S -->|"Wasm WebGPU (wasm32-webgpu)"| WASM["Wasm Linear Memory リングアリーナ\nqueue.writeBuffer(buf, off, cachedWasmU8, ptr, len)\n(JS 割り当て 0 回 / 単一 IPC コピー)"]

    UMA --> EXEC["GPU Compute & Render/Blit Pass (単一 Encoder Submit)"]
    DGPU --> EXEC
    WASM --> EXEC

    EXEC -->|"通常フレーム提示 (0 Readback!)"| PRES["Direct Present\nWebGPU Canvas / Native WGPUSurface / Flutter External Texture"]
    EXEC -->|"ヘッドレス検証 / ゲスト LOCAL->HOST 転送時のみ"| RB["gpu.ReadbackRing[T]\nMappedRead[T].slice ([]T 直接参照・追加 memcpy 0 回)"]
```

### 2.1 共有メモリレイアウト契約 (`@repr(c)`, `@gpu_layout`, `bitstruct`, SIMD)

Silica はエミュレータ向けに設計された型システム（`bitstruct`、固定長配列 `[N]T`、SIMD ベクトル `f32x4` / `u32x4` / `i32x4`、`@repr(c)`）を既に備えている。`std.gpu` はこれを拡張し、CPU と WGSL シェーダ間でバイト単位の完全一致をコンパイル時に保証する宣言属性 **`@gpu_layout(storage)`** および **`@gpu_layout(uniform)`** を導入する（Silica の原則に従い、`@` はトップレベル型宣言のみに付与する）。

#### Silica ⇔ C23 ⇔ WGSL 型マッピング表

| Silica 型 | C23 / `--portable-c` 型 | WGSL 型 | サイズ / アライン (`storage` / `uniform`) |
| :--- | :--- | :--- | :--- |
| `u32`, `i32`, `f32` | `uint32_t`, `int32_t`, `float` | `u32`, `i32`, `f32` | 4 B / 4 B |
| `bitstruct Flags : u32` | `uint32_t` (自動ビットパック) | `u32` (ビットシフト / `extractBits`) | 4 B / 4 B |
| `u16x2` / `[2]u32` / `[2]f32` | `uint32_t` / `uint32_t[2]` / `float[2]` | `u32` (pack2x16) / `vec2<u32>` / `vec2<f32>` | 4〜8 B / 4〜8 B |
| `f32x4`, `u32x4`, `i32x4` | `ext_vector_type(4)` / `vector_size(16)` | `vec4<f32>`, `vec4<u32>`, `vec4<i32>` | **16 B / 16 B** |
| `[N]T` (`stride(T)` が 16B 倍数または `storage`) | `T[N]` | `array<T, N>` | `N * sizeof(T)` / `alignof(T)` (`uniform` では要素ストライド 16B 倍数必須) |
| `@repr(c) @gpu_layout(storage) struct S` | `struct S` (`alignas` 付与) | `struct S` (`var<storage>`) | 全フィールド暗黙パディング禁止・末尾 `alignof(S)` 整合 |
| `@repr(c) @gpu_layout(uniform) struct U` | `struct alignas(16) U` | `struct U` (`var<uniform>`) | 全体サイズ 16B 倍数必須（`ParamRing[U]` はスロット間隔を `minUniformBufferOffsetAlignment` = 256B に自動整列） |

#### コンパイル時レイアウト診断 (`E0501`)
`gpu.Buffer[T]`, `gpu.Ring[T]`, `gpu.ParamRing[T]`, `gpu.ReadbackRing[T]` の型引数 `T` は **GPU Host-Shareable (`GpuPod`)** でなければならない。チェッカは以下の違反をコンパイル時に `E0501` として拒否する。

1. `NeedsDrop(T) == true`（`String`, `List`, `Map`, `Own` 等を含む Move 型）や生ポインタ (`*const`/`*mut`)、第2級借用 (`[]T`)、`usize`/`isize`（ターゲット依存幅）、`bool`（WGSL で host-shareable 不可）、エンディアン変換専用型（`u32be` 等）が含まれる場合。
2. C 構造体と WGSL 構造体の間で**暗黙のパディングずれ**が生じるフィールド配置（例: `u32` 1 個の直後に `_pad [3]u32` なしで `f32x4` を置いた場合）。エラーメッセージは不足パディングの正確なオフセットと修正案（`_pad [3]u32` の挿入）を提示する。
3. `@gpu_layout(uniform)` において配列要素ストライドまたは構造体サイズが 16 バイトの倍数でない場合。

> [!TIP]
> `slc bindgen --wgsl <dir> -o shaders_gen.wgsl` を実行すると、`@gpu_layout(...)` が付与された全 Silica `struct` と同パッケージ内の `bitstruct : u32` ビットフィールド抽出ヘルパ関数が WGSL コードとして決定論的に自動生成され、CPU 側とシェーダ側の構造体定義の乖離が原理的に発生しなくなる。

### 2.2 第2級借用 (`mut []T`, `[]T`) と `move` 所有権によるゼロコスト・マップ安全性

Silica v0.3 はライフタイム注釈やクロージャを持たない代わりに、**第2級借用スライス (`[]T`, `mut []T`)** と **Move 所有権 (`move` + 決定的 `drop`)** を備えている。`std.gpu` はこの 2 つを組み合わせることで、実行時オーバーヘッドゼロで「unmap / submit 後のマップ済みメモリへのダングリングアクセス」を**コンパイル時に 100% 排除**する。

```silica
// 1. Lease[T] は Move 型 (NeedsDrop)。リング内のマップ済み領域を予約する。
var lease = prim_ring.alloc(prim_count)

// 2. lease.slice は lease から借用された第2級スライス `mut []GsPrim` を返す。
let dst = lease.slice
for i in 0..<prim_count {
    dst[i] = GsPrim{ ... }
}

// 3. commit は `move self` (または `prim_ring.commit(move lease)`) で lease を消費し、
//    CPU ポインタを一切持たない軽量 Copy ハンドル `gpu.Span[GsPrim]` を返す。
let prim_span = prim_ring.commit(move lease)
```

Silica の借用チェッカ (`borrowck`) は、以下の全不正パターンを静的に検出・拒否する。

- **構造体・コレクションへの退避阻止 (`E0301`)**: `dst` (`mut []GsPrim`) は第2級借用であるため、`struct` フィールド、`enum` ペイロード、`List`、`Map`、`?mut []GsPrim` フィールド等に格納しようとすると即座に `E0301` となる。関数からのローカル借用返却も拒否される。
- **コミット／アンマップ後のダングリング書き込み阻止 (`E0302`)**: `dst` が `commit(move lease)` より後の行で 1 度でも参照されている場合、`lease` に対するアクティブな可変借用 (`activeBorrow`) が生存しているため、`commit(move lease)` の呼び出し自体が **`E0302: cannot move/mutably borrow lease while mutable borrow dst is still active`** でコンパイルエラーとなる。
- **二重コミット・移動後再スライス阻止 (`E0305`)**: `commit(move lease)` 実行後は `lease` が移動済み (`defMoved`) となるため、再度 `lease.slice` を呼ぶと **`E0305: use of moved value lease`** となる。
- **早期 `return` / `break` 時の安全な自動クリーンアップ (`slc_drop_*`)**: `commit` 前に早期リターンした場合でも、スコープ脱出時に自動生成される `slc_drop_gpu_Lease` が予約領域を安全にロールバック／アンマップする。

### 2.3 CPU → GPU アップロードのターゲット別最短経路 (UMA / Discrete / Wasm)

同じ `gpu.Ring[T]` API が、ターゲットごとのハードウェア特性に応じて物理的に最短の転送経路へコンパイルされる。

1. **Native 統合メモリアーキテクチャ (UMA: Apple Silicon Metal / iOS / Android Vulkan SoC / 内蔵 GPU)**:
   - `wgpu-native` の `WGPUNativeFeature_MappablePrimaryBuffers`（または Metal `MTLStorageModeShared` / Vulkan `DEVICE_LOCAL | HOST_VISIBLE | HOST_COHERENT`）により、`STORAGE | MAP_WRITE` バッファを 3 フレーム分（トリプルバッファリング）永続マップする。
   - `lease.slice` は GPU がシェーダから直接読む物理メモリアドレス上の `mut []T` を返す。`commit` はオフセットを進めるだけで、**CPU `memcpy` 0 回・ステージング DMA 0 回**で完了する。
2. **Native ディスクリート GPU (Desktop PCIe Vulkan / Direct3D 12)**:
   - ReBAR (Resizable BAR: `DEVICE_LOCAL | HOST_VISIBLE | HOST_COHERENT`) が利用可能な容量範囲では UMA と同じく **0 コピー**で直書きする。
   - 大容量 `DEVICE_LOCAL` 専用バッファに対しては、`Ring[T]` が永続マップ済み `HOST_VISIBLE | HOST_COHERENT | COPY_SRC` ステージングリング上の `mut []T` を返し、`dev.submit(move enc)` 時にダーティ範囲だけを単一の `copyBufferToBuffer` で一括 PCIe DMA 転送する（**CPU 側の中間 `memcpy` は 0 回**）。
   - `DeviceConfig.async_submit = true` 指定時も、バックグラウンド投入スレッドへ渡すのは完成済みの `WGPUCommandBuffer` ポインタ（8 バイト）のみであり、`mp_compute.c` のような入力データ本体の `Block` コピーは一切行わない。
3. **Wasm WebGPU (`wasm32-webgpu`)**:
   - **Wasm 線形メモリのハードウェア制約**: WebAssembly の `i32.load` / `i32.store` 命令は自身の `WebAssembly.Memory` (`memory 0`) しかアドレス指定できず、ブラウザ GPU プロセス共有メモリである `GPUBuffer.getMappedRange()` の外部 `ArrayBuffer` を Wasm ポインタとして直接参照することは仕様上不可能である。もし Wasm で `getMappedRange()` を使うと「Wasm 線形メモリ書き込み → JS で `getMappedRange()` へコピー → `unmap` → GPU `copyBufferToBuffer`」と逆に負荷が増える。
   - **Silica の最短解**: `wasm32-webgpu` では、`Ring[T]` のアリーナを **Wasm 線形メモリ内の 256B アライン済み連続領域**に直接確保する。Silica コードは `lease.slice` を介して Wasm メモリへ直接ストアし、`dev.submit(move enc)` 時に JS ブリッジが**キャッシュ済みの単一 `Uint8Array(wasm.memory.buffer)` ビュー**（`memory.grow` で detach された時のみ再生成）を用いて WebGPU の 5 引数オーバーロード:
     ```js
     queue.writeBuffer(gpuBuf, dstByteOffset, wasmU8View, srcWasmPtr, byteLength);
     ```
     をダーティスパンごとに 1 回だけ呼び出す。これにより **JS `TypedArray` の毎フレーム生成ゼロ**・**中間 JS 配列コピーゼロ**で、Wasm 線形メモリからブラウザ GPU プロセス IPC 共有メモリへの**単一コピー（ブラウザサンドボックスにおける物理下限）**を達成する。

### 2.4 GPU → Display ゼロリードバック画面提示と Flutter External Texture 連携

エミュレータのコンピュートレンダラが生成したフレーム出力（`gpu.Texture` または `gpu.Buffer[u32]` / `gpu.Span[u32]` のパック済み `RGBA8` ピクセル列）は、**CPU へ 1 バイトも読み戻すことなく** GPU 上で直接表示サーフェスへ提示される。

- **`enc.present_texture(src_tex, mut surface, cfg)` / `enc.present_buffer(src_buf, width, height, stride, mut surface, cfg)`**:
  WebGPU スワップチェーンの標準フォーマット（`bgra8unorm` 等）は多くの環境で `STORAGE_BINDING` 直接書き込みを許可しない。そのため `std.gpu` は頂点バッファ不要の軽量組み込みフルスクリーントライアングル Render Pass（`@builtin(vertex_index)` で 3 頂点生成、Nearest / Bilinear スケーリング、アスペクト比維持レターボックス、RGBA/BGRA 自動吸収）を内蔵し、**コンピュートパスと同一の `gpu.Encoder` 内**でサーフェステクスチャへ直接ラスタライズ出力する。
- **3 つのホストサーフェス統合**:
  1. **Wasm WebGPU**: HTML `<canvas>` / `OffscreenCanvas` の `GPUCanvasContext.getCurrentTexture()` へ直接出力。ブラウザコンポジタがそのまま合成表示する。
  2. **Native Standalone**: Wayland / X11 / Win32 `HWND` / macOS `CAMetalLayer` / Android `ANativeWindow` から生成した `WGPUSurface` へ直接 `wgpuSurfacePresent`。
  3. **Flutter / Dart FFI (`gpu.FlutterSurface`)**: `ui.decodeImageFromPixels` による CPU 経由の再アップロードを廃止し、Flutter の `TextureRegistry` GPU サーフェス共有機構と直結する。
     - **macOS / iOS**: `IOSurfaceRef` 共有 `MTLTexture`（`CVPixelBuffer` 経由で Flutter Impeller/Skia が GPU ゼロコピー参照）
     - **Android**: `AHardwareBuffer` / `SurfaceProducer` `ANativeWindow` 共有 Vulkan イメージ
     - **Windows**: DXGI Shared Handle (`IDXGISurface`)
     - **Linux**: DMA-BUF / `EGLImage`（非対応ドライバのみ `FlPixelBufferTexture` 自動フォールバック）

### 2.5 ダーティページ追跡 (`gpu.DirtyPages`) と非同期リードバックリング (`gpu.ReadbackRing[T]`)

`fnesemu` の `GsCompute`（8 KiB ページ）、`DcCompute`（テクスチャスパン）、`GeCompute`（4 KiB ページ `synced | cpuDirty | gpuNewer`）がそれぞれ独自実装していた VRAM コヒーレンシ追跡を **`gpu.DirtyPages`** として標準提供する。

- `u64` ビットセットと `clz` / ビット走査により、隣接する `CpuDirty` ページ群や `GpuNewer` ページ群を最小個数の連続バイトスパン `(offset, byte_len)` に自動結合し、ゼロアロケーションで差分アップロード／差分リードバックを行う。
- リードバックが必要な場合（ヘッドレス自動テスト `frame_check` / `core_check` や、ゲスト CPU による `GpuNewer` VRAM ページ読み出し）には **`gpu.ReadbackRing[T]`**（デフォルト 3 スロットの `MAP_READ | COPY_DST` リング）を使用する:
  - コピー命令はコンピュートパスと**同じ `gpu.Encoder`** に `let ticket = enc.copy_to_readback(src_buf, src_elem_off, elem_count, mut rb_ring)` で記録されるため、余分な `queue.submit` が発生しない。
  - 完了後、`MappedRead[T].slice` が返す不変第2級スライス `[]T` を通じてマップ済みメモリを**インプレースで直接検査・比較**でき、一時バッファへの `memcpy` が不要となる。

---

## 3. `std.gpu` パブリック API 仕様

すべての API は `import std.gpu` により `gpu.*` 名前空間で提供される。ジェネリクスは `[T]`、設定記述子はデフォルト値を持つ Copy `struct` + `..` カスケード、GPU リソースハンドルはすべて **Move 型（決定的 `drop` による自動解放）** である。

### 3.1 デバイス初期化・アダプタ列挙

```silica
package gpu

pub enum BackendMask {
    Default = 0      // Vulkan | Metal | D3D12 | Browser WebGPU
    Vulkan  = 1
    Metal   = 4
    Dx12    = 8
}

pub enum Power {
    HighPerf = 0
    LowPower = 1
}

pub enum AdapterKind {
    Discrete   = 0
    Integrated = 1
    Cpu        = 2
    Unknown    = 3
}

pub struct AdapterInfo {
    pub name String
    pub backend Str
    pub kind AdapterKind
    pub is_uma bool
}

pub struct DeviceLimits {
    pub max_storage_buffer_size u64
    pub max_buffer_size u64
    pub max_storage_buffers_per_stage u32
    pub max_workgroup_storage_size u32
    pub max_invocations_per_workgroup u32
    pub max_workgroups_per_dim u32
    pub uniform_offset_align u32
}

pub struct DeviceConfig {
    pub adapter_filter Str
    pub backends BackendMask
    pub power Power
    pub timestamps bool          // パス内 GPU タイムスタンプ計測を要求
    pub metrics bool             // アップロード/ディスパッチ統計を有効化
    pub async_submit bool        // Native: ペイロード0コピーの非同期投入スレッドを有効化
    pub debug_validation bool    // --debug ビルド時は自動で true
    pub label Str
}

impl DeviceConfig {
    pub fn default() DeviceConfig
}

// 利用可能なアダプタ一覧を返す（デバイスを開かずに列挙）
pub fn adapters(backends BackendMask) List[AdapterInfo]

// 条件に一致する最初の GPU デバイスを開く（失敗時は none）
pub fn open(cfg DeviceConfig) ?Device
pub fn open_or_err(cfg DeviceConfig) ( ?Device, String )

// Move 型 (NeedsDrop): スコープ終了時にパイプラインキャッシュ・ワーカー・Queue・Device を決定的解放
pub struct Device { /* opaque generational handle */ }

impl Device {
    pub fn name(self) Str
    pub fn is_uma(self) bool              // 統合メモリ (0コピー MAP_WRITE|STORAGE) 対応か
    pub fn can_block(self) bool           // Native: true, Wasm WebGPU: false
    pub fn has_timestamps(self) bool
    pub fn limits(self) DeviceLimits
    pub fn last_error(self) ?Str

    pub fn encoder(mut self) Encoder
    pub fn submit(mut self, move enc Encoder) Submission
    pub fn poll(mut self, wait bool) bool
    pub fn wait_submission(mut self, sub Submission) bool

    pub fn set_metrics(mut self, enabled bool)
    pub fn take_metrics(mut self) Metrics
    pub fn pipeline_compilations(self) u32
}
```

### 3.2 型付きバッファ・フレームリング・ダーティページ管理

```silica
pub bitstruct BufferUsage : u32 {
    storage      u1
    read_only    u1
    uniform      u1
    indirect     u1
    vertex       u1
    index        u1
    copy_src     u1
    copy_dst     u1
    _            u24 = 0
}

// GPU 常駐の型付きバッファ (Move, NeedsDrop; T は GpuPod 検証 E0501 対象)
pub struct Buffer[T] { /* opaque handle */ }

// CPU ポインタを持たない軽量範囲参照 (Copy, 16 bytes)
pub struct Span[T] {
    pub buf_id u32
    pub gen u32
    pub elem_offset u32
    pub count u32
}

impl Device {
    pub fn buffer[T](mut self, count usize, usage BufferUsage, label Str) Buffer[T]
    pub fn storage_rw[T](mut self, count usize, label Str) Buffer[T]
    pub fn storage_ro[T](mut self, count usize, label Str) Buffer[T]

    // N フレーム（既定 3）回転のゼロコピー・トランジェントアップロードリング
    pub fn ring[T](mut self, cap_per_frame usize, frames u32, label Str) Ring[T]

    // 256B (uniform_offset_align) 自動整列の動的オフセット Uniform リング
    pub fn param_ring[T](mut self, max_dispatches usize, frames u32, label Str) ParamRing[T]
}

impl Buffer[T] {
    pub fn len(self) usize
    pub fn byte_len(self) u64
    pub fn span(self, elem_offset usize, count usize) Span[T]
    pub fn all(self) Span[T]
}

// トランジェント Storage / Vertex / Data アップロードリング (Move, NeedsDrop)
pub struct Ring[T] { /* opaque handle */ }

// マップ済み領域のスコープ付き予約ガード (Move, NeedsDrop)
pub struct Lease[T] { /* opaque handle */ }

impl Lease[T] {
    // Lease から借用された第2級スライス (E0301/E0302 により commit 後の参照はコンパイルエラー)
    pub fn slice(mut self) mut []T
}

impl Ring[T] {
    pub fn next_frame(mut self)                      // 古いフレームのスロットを再利用可能にする
    pub fn alloc(mut self, count usize) Lease[T]     // マップ済み領域を直接予約 (0 コピー)
    pub fn commit(mut self, move lease Lease[T]) Span[T]
    pub fn push_slice(mut self, src []T) Span[T]     // 既存スライスからの 1 ステップ書き込み
    pub fn backing_buffer(self) Buffer[T]            // BindGroup 事前バインド用
}

// 動的オフセット Uniform 専用リング (Move, NeedsDrop)
pub struct ParamRing[T] { /* opaque handle */ }

impl ParamRing[T] {
    pub fn next_frame(mut self)
    // T を 1 スロット書き込み、setBindGroup 用の 256B 整列済み動的バイトオフセットを返す
    pub fn push(mut self, val T) u32
    pub fn alloc_many(mut self, count usize) (Lease[T], u32) // 連続スロット確保 + 先頭 byte offset
    pub fn commit_many(mut self, move lease Lease[T])
}

// エミュレータ VRAM 用ページ状態トラッカ (Move, NeedsDrop, ゼロ動的確保ビットセット)
pub enum PageState {
    Synced   = 0
    CpuDirty = 1
    GpuNewer = 2
}

pub struct PageSpan {
    pub first_page u32
    pub page_count u32
    pub byte_offset u64
    pub byte_len u64
}

pub struct DirtyPages { /* u64 bitsets for cpu_dirty & gpu_newer */ }

impl DirtyPages {
    pub fn new(total_bytes usize, page_shift u8) DirtyPages
    pub fn state_of(self, page u32) PageState
    pub fn mark_cpu_dirty(mut self, byte_offset usize, byte_len usize)
    pub fn mark_gpu_newer(mut self, byte_offset usize, byte_len usize)
    pub fn has_cpu_dirty(self) bool
    pub fn has_gpu_newer_in(self, byte_offset usize, byte_len usize) bool
    // 連続する CpuDirty / GpuNewer ページ範囲をイテレーション用に順次取り出して Synced に戻す
    pub fn pop_next_cpu_dirty(mut self) ?PageSpan
    pub fn pop_next_gpu_newer(mut self, first_page u32, last_page u32) ?PageSpan
    pub fn reset_all(mut self, state PageState)
}
```

### 3.3 テクスチャ・サンプラ・サーフェス

```silica
pub enum TextureFormat {
    Rgba8Unorm     = 0
    Bgra8Unorm     = 1
    Rgba8Uint      = 2
    Rgba16Float    = 3
    R32Uint        = 4
    R32Float       = 5
    Depth24Plus    = 6
    Depth32Float   = 7
}

pub bitstruct TextureUsage : u32 {
    sampled       u1
    storage_write u1
    storage_read  u1
    render_target u1
    copy_src      u1
    copy_dst      u1
    _             u26 = 0
}

pub enum Filter {
    Nearest = 0
    Linear  = 1
}

pub struct TextureConfig {
    pub width u32
    pub height u32
    pub mip_levels u32
    pub format TextureFormat
    pub usage TextureUsage
    pub label Str
}

impl TextureConfig {
    pub fn storage_rgba8(width u32, height u32) TextureConfig
    pub fn sampled_rgba8(width u32, height u32) TextureConfig
}

pub struct Texture { /* opaque handle, Move, NeedsDrop */ }
pub struct Sampler { /* opaque handle, Move, NeedsDrop */ }
pub struct Surface { /* opaque handle, Move, NeedsDrop */ }

pub struct PresentConfig {
    pub filter Filter
    pub preserve_aspect bool
    pub swap_rb bool          // ABGR <-> ARGB パック形式のシェーダ内ゼロコスト入れ替え
    pub clear_rgba u32
}

impl PresentConfig {
    pub fn pixel_perfect() PresentConfig   // Nearest + preserve_aspect=true
    pub fn smooth() PresentConfig          // Linear  + preserve_aspect=true
}

impl Device {
    pub fn texture(mut self, cfg TextureConfig) Texture
    pub fn sampler(mut self, filter Filter) Sampler

    // Wasm WebGPU: CSS セレクタ ID (例: "#screen") または canvas ID から Surface 構築
    pub fn surface_from_canvas(mut self, selector Str) ?Surface

    // Native: OS ウィンドウハンドル / Flutter External Texture 共有サーフェス構築
    pub fn surface_from_window(mut self, display_ptr *mut u8, window_ptr *mut u8, w u32, h u32) ?Surface
    pub fn surface_for_flutter(mut self, width u32, height u32) ?Surface
}

impl Surface {
    pub fn resize(mut self, width u32, height u32)
    pub fn flutter_texture_id(self) i64    // Flutter Texture(textureId: ...) に渡す ID
}
```

### 3.4 シェーダ・バインドレイアウト・パイプライン・`KernelSet`

`std.gpu` は 2 階層のパイプライン API を提供する。
1. **`gpu.KernelSet`**: `mp_compute` の設計思想を継承・進化させた**超簡潔マルチカーネル API**。1 つの WGSL ソース、複数のコンピュートエントリポイント名、`@group(0)` のリソース配列からレイアウト推論・LRU キャッシュ検索・`BindGroup` 構築を一括実行する。Storage Buffer だけでなく **Storage / Sampled Texture** も `@group(0)` に混在バインドできる。
2. **汎用 `gpu.Shader` / `gpu.BindLayout` / `gpu.ComputePipeline` / `gpu.RenderPipeline`**: 複数バインドグループ (`@group(0..3)`) やカスタムレンダーパスが必要な高度なパイプライン向け。

```silica
pub enum BindingAccess {
    StorageRW       = 0   // var<storage, read_write>
    StorageRO       = 1   // var<storage, read>
    Uniform         = 2   // var<uniform>
    DynamicUniform  = 3   // var<uniform> (hasDynamicOffset = true)
    StorageTexWrite = 4   // texture_storage_2d<..., write>
    SampledTex      = 5   // texture_2d<f32>
    SamplerBind     = 6   // sampler
}

pub enum BindResource {
    Buf(u32, u32, u64, u64)   // raw buffer handle + offset + size (型付きヘルパ経由で生成)
    Tex(u32, u32)             // texture handle
    Samp(u32, u32)            // sampler handle
}

pub struct BindEntry {
    pub binding u32
    pub access BindingAccess
    pub resource BindResource
}

// 型安全なバインディングエントリ構築ヘルパ
pub fn bind_rw[T](binding u32, buf Buffer[T]) BindEntry
pub fn bind_ro[T](binding u32, buf Buffer[T]) BindEntry
pub fn bind_ring_ro[T](binding u32, ring Ring[T]) BindEntry
pub fn bind_dyn_param[T](binding u32, ring ParamRing[T]) BindEntry
pub fn bind_storage_tex(binding u32, tex Texture) BindEntry
pub fn bind_sampled_tex(binding u32, tex Texture) BindEntry
pub fn bind_sampler(binding u32, samp Sampler) BindEntry

// 1 WGSL + 複数エントリポイント + @group(0) 共有バインドセット (Move, NeedsDrop, 自動 LRU キャッシュ)
pub struct KernelSet { /* opaque handle */ }

impl Device {
    pub fn kernel_set(
        mut self,
        wgsl Str,
        entries []Str,
        bindings []BindEntry,
        label Str,
    ) ?KernelSet
}

// 汎用シェーダ・パイプライン API (Move, NeedsDrop)
pub struct Shader { /* opaque handle */ }
pub struct BindLayout { /* opaque handle */ }
pub struct BindGroup { /* opaque handle */ }
pub struct ComputePipeline { /* opaque handle */ }

impl Device {
    pub fn shader_wgsl(mut self, wgsl Str, label Str) ?Shader
    pub fn compute_pipeline(mut self, shader Shader, entry Str, layouts []BindLayout) ?ComputePipeline
    pub fn bind_group(mut self, layout BindLayout, entries []BindEntry) BindGroup
}
```

### 3.5 バッチコマンドエンコーダと `..` カスケードパス API

```silica
// KernelSet 一括ディスパッチ用の軽量コマンド構造体 (Copy, 20 bytes)
@repr(c)
pub struct DispatchStep {
    pub kernel_idx u32
    pub wg_x u32
    pub wg_y u32
    pub wg_z u32
    pub dyn_param_offset u32
}

pub struct Submission {
    pub seq u64
}

// コマンドエンコーダ (Move, NeedsDrop)
pub struct Encoder { /* opaque handle */ }

// コンピュートパスエンコーダ (Move, NeedsDrop: drop または end で自動クローズ)
pub struct ComputePass { /* opaque handle */ }

impl Encoder {
    // 1. カスケード対応の明示的コンピュートパス
    pub fn begin_compute(mut self, label Str) ComputePass

    // 2. mp_compute 互換の高速バッチ実行（パイプライン切替最小化 + タイムスタンプ自動記録）
    pub fn run_kernels(mut self, ks KernelSet, steps []DispatchStep)

    // 3. バッファ間・リング→VRAM 間の GPU コピー（同一 Submit 内で実行）
    pub fn copy_buffer[T](mut self, src Span[T], mut dst Buffer[T], dst_elem_offset usize)
    pub fn copy_bytes[T](mut self, src Buffer[T], src_byte_off u64, mut dst Buffer[T], dst_byte_off u64, byte_len u64)

    // 4. ゼロリードバック画面提示（Storage Texture または Storage Buffer から Surface へ直接描画）
    pub fn present_texture(mut self, src Texture, mut surf Surface, cfg PresentConfig)
    pub fn present_buffer(
        mut self,
        src Buffer[u32],
        elem_offset u32,
        width u32,
        height u32,
        stride_pixels u32,
        mut surf Surface,
        cfg PresentConfig,
    )

    // 5. 非同期リードバック予約（同一 Encoder 内に copyBufferToBuffer を統合記録！）
    pub fn copy_to_readback[T](
        mut self,
        src Buffer[T],
        elem_offset usize,
        count usize,
        mut ring ReadbackRing[T],
    ) ReadTicket[T]
}

impl ComputePass {
    pub fn kernel(mut self, ks KernelSet, kernel_idx u32)
    pub fn kernel_dyn(mut self, ks KernelSet, kernel_idx u32, dyn_offset u32)
    pub fn pipeline(mut self, pipe ComputePipeline)
    pub fn bind(mut self, group_idx u32, group BindGroup)
    pub fn bind_dyn(mut self, group_idx u32, group BindGroup, dyn_offset u32)
    pub fn dispatch(mut self, wg_x u32, wg_y u32, wg_z u32)
    pub fn dispatch_1d(mut self, total_invocations u32, wg_size u32)
    pub fn dispatch_2d(mut self, width u32, height u32, wg_x u32, wg_y u32)
    pub fn dispatch_indirect(mut self, indirect_buf Buffer[u32], elem_offset u32)
    pub fn end(move self)
}
```

### 3.6 非同期リードバックと Wasm シングルスレッド非ブロッキング統合

```silica
pub struct ReadTicket[T] {
    pub slot u32
    pub seq u64
    pub count usize
}

// マップ済み読み取りガード (Move, NeedsDrop: スコープ終了時に自動 unmap & スロット返却)
pub struct MappedRead[T] { /* opaque handle */ }

impl MappedRead[T] {
    // マップ済みメモリを直接指す不変第2級スライス (Native では追加 memcpy 0 回!)
    pub fn slice(self) []T
}

pub enum Poll[T] {
    Ready(T)
    Pending
    Failed(String)
}

pub struct ReadbackRing[T] { /* N-slot MAP_READ ring, Move, NeedsDrop */ }

impl Device {
    pub fn readback_ring[T](mut self, max_count usize, slots u32, label Str) ReadbackRing[T]
}

impl ReadbackRing[T] {
    // 非ブロッキング取得 (Native / Wasm 共通)
    pub fn poll(mut self, mut dev Device, ticket ReadTicket[T]) Poll[MappedRead[T]]

    // Native 専用ブロッキング待機 (指定 ticket の WGPUSubmissionIndex のみ待機。Wasm では Failed を返す)
    pub fn wait(mut self, mut dev Device, ticket ReadTicket[T]) Poll[MappedRead[T]]
}
```

#### Wasm WebGPU のシングルスレッド非ブロッキング制約に対する設計

Web ブラウザ上の Wasm はシングルスレッドのイベントループ上で動作するため、`requestAdapter` / `requestDevice` / `mapAsync` の JS Promise をスピンループで待つことはできない（イベントループがデッドロックする）。`std.gpu` は Silica に複雑な `async`/`await` 関数カラーリングを持ち込むことなく、以下の 3 つの仕組みで Native と Wasm のコードを統一する。

1. **起動時の Promise 事前解決による同期 `gpu.open(cfg)`**:
   `slc build --target=wasm32-webgpu` が生成する軽量 JS ブートストラップ (`<out>.webgpu.mjs`) が、Wasm エントリポイント (`@export(wasm)` の `init` / `main`) を呼ぶ**前**に `await navigator.gpu.requestAdapter()` と `await adapter.requestDevice()` を解決し、ハンドルテーブルの既定デバイススロットへ登録する。そのため Silica コード内の `gpu.open(cfg)` は Wasm でも**同期関数のまま即座に `some(dev)` を返す**。
2. **通常フレーム描画ではそもそもリードバック待機が不要**:
   `enc.present_buffer` / `enc.present_texture` により画面提示が GPU 内で完結するため、60fps の `requestAnimationFrame` ループ (`@export(wasm) pub fn on_frame(...)`) は一度も `mapAsync` を待たずにノンブロッキングで走り続ける。
3. **ゲスト `LOCAL -> HOST` VRAM 同期時の `Poll.Pending` ステートマシン（＋JSPI オプション）**:
   ゲスト CPU が GPU 上の最新 VRAM を読む必要がある稀なケース（`GsCompute.beginDownload` 等）では、`dev.can_block` が `true` (Native) なら `rb_ring.wait(mut dev, ticket)` で即座に同期完了し、`false` (Wasm) なら `rb_ring.poll(mut dev, ticket)` が `Poll.Pending` を返すため、エミュレータステップ関数は `StepStatus.WaitGpu` を返して一旦 JS イベントループへ制御を戻し、`mapAsync.then(...)` コールバックから正確な PC で再開する（さらに Chrome/Firefox の **Wasm JSPI (`WebAssembly.Suspending`)** 有効ビルド `--wasm-jspi` では `rb_ring.wait` 自体が Wasm スタックを透過的にサスペンド／レジューム可能）。

### 3.7 メトリクス・GPU タイムスタンプ計測・`--debug` 検証レイヤ連携

```silica
pub struct KernelTiming {
    pub kernel_idx u32
    pub name Str
    pub dispatches u32
    pub workgroups u64
    pub gpu_ns u64
}

pub struct Metrics {
    pub submits u64
    pub upload_calls u64
    pub upload_bytes u64
    pub readback_calls u64
    pub readback_bytes u64
    pub ring_direct_bytes u64      // 0コピー直接マップ書き込みバイト数
    pub shader_compile_us u64
    pub pipeline_compile_us u64
    pub first_dispatch_us u64
    pub map_wait_us u64
    pub kernels List[KernelTiming] // timestamps=true 時に GPU 実測ナノ秒を格納
}
```

- **`slc build --debug` との統合**:
  `--debug` フラグ指定時、コンパイラは `-DSLC_GPU_DEBUG=1` を自動定義する。このモードでは全パイプライン生成・コマンドエンコードが WebGPU `pushErrorScope('validation')` / `popErrorScope()`（および Native `wgpu` バリデーションレイヤ）で自動的に囲まれ、リソース生成箇所の Silica ファイル名・行番号 (`file.slc:142`) が GPU オブジェクトの `label` に自動注入されるため、WGSL バインディング不一致やサイズ超過が発生した瞬間に正確な `.slc` 行番号付きで診断が出力される。

---

## 4. 実践 Silica コード例

### 4.1 エミュレータ GPU コンピュートパイプライン（ゼロリードバック提示 + ヘッドレス検証）

`fnesemu` の `GsCompute` / `GeCompute` に相当する「プリミティブセットアップ → 16x16 タイルビニング → ラスタライズ → Direct Present（またはヘッドレス検証リードバック）」の全工程を、**手動ワードパッキングゼロ・画面提示リードバックゼロ**で記述した完全な Silica コード例を示す。

```silica
package emugpu

import std.gpu

const FB_W u32 = 640
const FB_H u32 = 480
const TILES_X u32 = 40
const TILES_Y u32 = 30
const VRAM_WORDS usize = 1048576 // 4 MiB = 1M u32 words
const MAX_PRIMS usize = 65536
const MAX_BATCHES usize = 1024

// u32 に隙間なく自動パックされる描画フラグ (WGSL 側では単一の u32 として参照)
bitstruct PrimFlags : u32 {
    textured   u1
    gouraud    u1
    alpha_test u1
    blend_mode u2
    psm        u4
    _          u23 = 0
}

// @gpu_layout(storage) により WGSL `struct GpuPrim` との完全なレイアウト一致を E0501 で静的検証
@repr(c)
@gpu_layout(storage)
pub struct GpuPrim {
    xy0   [2]f32
    xy1   [2]f32
    xy2   [2]f32
    uv0   [2]f32
    uv1   [2]f32
    uv2   [2]f32
    rgba0 u32
    rgba1 u32
    rgba2 u32
    z     u32
    flags PrimFlags
    clut  u32
    _pad  [2]u32
}

// 16B アライン検証済み Uniform ブロック (ParamRing が自動で 256B ストライドへ配置)
@repr(c)
@gpu_layout(uniform)
pub struct BatchParams {
    fb_base_words u32
    fb_stride_px  u32
    prim_start    u32
    prim_count    u32
    scissor_min   [2]u32
    scissor_max   [2]u32
}

const K_SETUP  u32 = 0
const K_BIN    u32 = 1
const K_RASTER u32 = 2
const K_SCAN   u32 = 3

const RASTER_WGSL Str = "
struct GpuPrim {
    xy0: vec2<f32>, xy1: vec2<f32>, xy2: vec2<f32>,
    uv0: vec2<f32>, uv1: vec2<f32>, uv2: vec2<f32>,
    rgba0: u32, rgba1: u32, rgba2: u32, z: u32,
    flags: u32, clut: u32, pad0: u32, pad1: u32,
}
struct BatchParams {
    fb_base_words: u32, fb_stride_px: u32,
    prim_start: u32, prim_count: u32,
    scissor_min: vec2<u32>, scissor_max: vec2<u32>,
}
@group(0) @binding(0) var<storage, read_write> vram: array<u32>;
@group(0) @binding(1) var<storage, read>       prims: array<GpuPrim>;
@group(0) @binding(2) var<storage, read_write> bins: array<u32>;
@group(0) @binding(3) var<storage, read_write> scanout: array<u32>;
@group(0) @binding(4) var<uniform>             params: BatchParams;

@compute @workgroup_size(64, 1, 1)
fn setup(@builtin(global_invocation_id) gid: vec3<u32>) { /* edge setup */ }

@compute @workgroup_size(8, 8, 1)
fn bin(@builtin(global_invocation_id) gid: vec3<u32>) { /* 16x16 tile binning */ }

@compute @workgroup_size(8, 8, 1)
fn raster(@builtin(global_invocation_id) gid: vec3<u32>) {
    if (gid.x >= params.scissor_max.x || gid.y >= params.scissor_max.y) { return; }
    let idx = params.fb_base_words + gid.y * params.fb_stride_px + gid.x;
    vram[idx] = 0xFF204080u;
}

@compute @workgroup_size(8, 8, 1)
fn scan(@builtin(global_invocation_id) gid: vec3<u32>) {
    if (gid.x >= 640u || gid.y >= 480u) { return; }
    let p = gid.y * 640u + gid.x;
    scanout[p] = vram[params.fb_base_words + p];
}
"

pub struct GsRenderer {
    dev        gpu.Device
    vram_buf   gpu.Buffer[u32]
    bins_buf   gpu.Buffer[u32]
    scan_buf   gpu.Buffer[u32]
    prim_ring  gpu.Ring[GpuPrim]
    param_ring gpu.ParamRing[BatchParams]
    readback   gpu.ReadbackRing[u32]
    kernels    gpu.KernelSet
    pages      gpu.DirtyPages
    surface    ?gpu.Surface
}

impl GsRenderer {
    pub fn create(headless bool) ?GsRenderer {
        var dev = gpu.open(
            gpu.DeviceConfig.default
                ..power = gpu.Power.HighPerf
                ..timestamps = false
                ..async_submit = true
                ..label = "emugpu_gs",
        ) ?? return none

        let vram_buf = dev.storage_rw[u32](VRAM_WORDS, "gs_vram")
        let bins_buf = dev.storage_rw[u32]((TILES_X * TILES_Y * 64).usize, "gs_bins")
        let scan_buf = dev.storage_rw[u32]((FB_W * FB_H).usize, "gs_scanout")
        let prim_ring = dev.ring[GpuPrim](MAX_PRIMS, 3, "gs_prims")
        let param_ring = dev.param_ring[BatchParams](MAX_BATCHES, 3, "gs_params")
        let readback = dev.readback_ring[u32]((FB_W * FB_H).usize, 3, "gs_readback")

        let entries [4]Str = ["setup", "bin", "raster", "scan"]
        let binds [5]gpu.BindEntry = [
            gpu.bind_rw(0, vram_buf),
            gpu.bind_ring_ro(1, prim_ring),
            gpu.bind_rw(2, bins_buf),
            gpu.bind_rw(3, scan_buf),
            gpu.bind_dyn_param(4, param_ring),
        ]
        let kernels = dev.kernel_set(RASTER_WGSL, entries[0:4], binds[0:5], "gs_kernels") ?? return none
        let surf = if headless { none } else { dev.surface_from_canvas("#screen") }

        // 途中で none 返却した場合も、既に生成された Move バッファ群は逆順 slc_drop_* で自動解放される
        some(GsRenderer{
            dev: move dev,
            vram_buf: move vram_buf,
            bins_buf: move bins_buf,
            scan_buf: move scan_buf,
            prim_ring: move prim_ring,
            param_ring: move param_ring,
            readback: move readback,
            kernels: move kernels,
            pages: gpu.DirtyPages.new(VRAM_WORDS * 4, 13), // 8 KiB pages (1 << 13)
            surface: move surf,
        })
    }

    // 1 フレーム分の描画とゼロリードバック画面提示（またはヘッドレス検証チケット発行）
    pub fn render_frame(
        mut self,
        host_vram []u32,
        prims []GpuPrim,
        mut vram_stage gpu.Ring[u32],
    ) ?gpu.ReadTicket[u32] {
        self.prim_ring.next_frame
        self.param_ring.next_frame
        vram_stage.next_frame

        var enc = self.dev.encoder

        // 1. CPU で書き換えられたダーティ VRAM ページのみを連続スパン結合してアップロード
        while true {
            if let sp = self.pages.pop_next_cpu_dirty {
                let word_off = (sp.byte_offset >> 2).usize
                let word_cnt = (sp.byte_len >> 2).usize
                let staged = vram_stage.push_slice(host_vram[word_off : word_off + word_cnt])
                enc.copy_buffer(staged, mut self.vram_buf, word_off)
            } else {
                break
            }
        }

        // 2. プリミティブ配列をマップ済みフレームリングへ書き込み & 動的パラメータ登録
        let prim_span = self.prim_ring.push_slice(prims)
        let param_off = self.param_ring.push(BatchParams{
            fb_base_words: 0,
            fb_stride_px: FB_W,
            prim_start: prim_span.elem_offset,
            prim_count: prim_span.count,
            scissor_min: [0, 0],
            scissor_max: [FB_W, FB_H],
        })

        // 3. `..` カスケードによる単一パス内マルチカーネルエンコード
        var pass = enc.begin_compute("gs_frame_pass")
        pass
            ..kernel_dyn(self.kernels, K_SETUP, param_off)
            ..dispatch_1d(prim_span.count, 64)
            ..kernel_dyn(self.kernels, K_BIN, param_off)
            ..dispatch_2d(TILES_X, TILES_Y, 8, 8)
            ..kernel_dyn(self.kernels, K_RASTER, param_off)
            ..dispatch_2d(FB_W, FB_H, 8, 8)
            ..kernel_dyn(self.kernels, K_SCAN, param_off)
            ..dispatch_2d(FB_W, FB_H, 8, 8)
        pass.end

        self.pages.mark_gpu_newer(0, (FB_W * FB_H * 4).usize)

        // 4A. Surface 接続時: CPU へ 1 バイトも戻さず同一 Submit で直接画面提示！
        if let surf = self.surface {
            // Note: self.surface を mut 参照するため switch / パターン更新で直接提示
        }
        if self.surface.is_some {
            var surf = self.surface.unwrap
            enc.present_buffer(
                self.scan_buf,
                0,
                FB_W,
                FB_H,
                FB_W,
                mut surf,
                gpu.PresentConfig.pixel_perfect,
            )
            self.surface = some(move surf)
            let _sub = self.dev.submit(move enc)
            return none
        }

        // 4B. ヘッドレス検証モード: 同一 Encoder 内にリードバック予約を統合して単一 Submit
        let ticket = enc.copy_to_readback(self.scan_buf, 0, (FB_W * FB_H).usize, mut self.readback)
        let _sub = self.dev.submit(move enc)
        some(ticket)
    }

    // ヘッドレス E2E テスト用: マップ済みバッファを []u32 として追加 memcpy なしで直接 CRC 計算
    pub fn verify_headless_crc(mut self, ticket gpu.ReadTicket[u32]) ?u32 {
        switch self.readback.wait(mut self.dev, ticket) {
        case gpu.Poll.Ready(guard):
            let px = guard.slice // []u32: getConstMappedRange 直結の第2級借用！
            var hash u32 = 0x811C9DC5
            for i in 0..<px.len {
                hash = (hash ^ px[i]) * 0x01000193
            }
            // スコープ終了時に guard が自動 drop -> wgpuBufferUnmap & スロット返却
            some(hash)
        case gpu.Poll.Pending:
            none
        case gpu.Poll.Failed(_err):
            none
        }
    }
}
```

### 4.2 フレームリング・ゼロコピーアップロードとコンパイル時安全性 (`E0301` / `E0302` / `E0305`)

中間 CPU 配列すら作らず、エミュレータのコマンドリストデコーダから直接マップ済み GPU リングへ頂点を書き込むゼロコピーパターンと、Silica コンパイラが静的に阻止するバグの例を示す。

```silica
package upload_demo

import std.gpu

pub fn decode_and_upload_triangles(
    mut ring gpu.Ring[emugpu.GpuPrim],
    cmd_fifo []u32,
    tri_count usize,
) gpu.Span[emugpu.GpuPrim] {
    var lease = ring.alloc(tri_count)
    let out = lease.slice // mut []GpuPrim (第2級借用)

    for i in 0..<tri_count {
        let base = i * 4
        let packed_xy = cmd_fifo[base]
        let x = bits.extract(packed_xy, 15, 0).f32 * 0.0625
        let y = bits.extract(packed_xy, 31, 16).f32 * 0.0625

        // カスケード `..` でマップ済み GPU メモリ上の構造体フィールドを直接初期化・更新
        out[i] = emugpu.GpuPrim{
            xy0: [x, y],
            xy1: [x + 16.0, y],
            xy2: [x, y + 16.0],
            uv0: [0.0, 0.0],
            uv1: [1.0, 0.0],
            uv2: [0.0, 1.0],
            rgba0: cmd_fifo[base + 1],
            rgba1: cmd_fifo[base + 2],
            rgba2: cmd_fifo[base + 3],
            z: 0x0000FFFF,
            flags: emugpu.PrimFlags{textured: 1, gouraud: 1, alpha_test: 0, blend_mode: 1, psm: 0},
            clut: 0,
            _pad: [0, 0],
        }
    }

    // out の最終使用がここで終わっているため、move lease による commit が許可される
    ring.commit(move lease)
}
```

もし開発者が誤ってマップ済みスライスをエスケープさせたり、`commit` 後に書き込んだりすると、`slc check` は以下のコンパイルエラーで即座に拒否する。

```text
error[E0301]: second-class borrow type `mut []GpuPrim` cannot be stored in struct `BadCache` field `saved`
  --> src/bad.slc:12:5
   |
12 |     saved mut []GpuPrim
   |     ^^^^^^^^^^^^^^^^^^^ field has second-class type `mut []GpuPrim`
   = help: slices (`[]T`, `mut []T`) and `view` types may only be used as parameters or local borrows

error[E0302]: cannot mutably borrow `lease` while mutable borrow `out` (`lease`) is still active
  --> src/bad.slc:24:22
   |
19 |     let out = lease.slice
   |               ----------- active mutable borrow `out` created here
...
24 |     let span = ring.commit(move lease)
   |                            ^^^^^^^^^^ conflicting mutable access to `lease`
25 |     out[0].z = 0
   |     --- `out` later used here
```

### 4.3 Wasm WebGPU ビルドとゼロアロケーション JS ホストブリッジ + Flutter FFI 連携

#### (A) Wasm WebGPU ターゲット (`slc build --target=wasm32-webgpu`)

Silica 側は `@export(wasm)` を付与したライフサイクル関数を公開するだけでよい。

```silica
package web_app

import emugpu

var g_renderer ?emugpu.GsRenderer = none
var g_vram [1048576]u32 = [0; 1048576]

@export(wasm)
pub fn app_init() bool {
    g_renderer = emugpu.GsRenderer.create(false)
    g_renderer.is_some
}

@export(wasm)
pub fn app_frame(prim_ptr *const emugpu.GpuPrim, prim_count usize) {
    if let r = move g_renderer {
        var renderer = move r
        var stage = renderer.dev.ring[u32](65536, 3, "vram_stage")
        let prims = unsafe { gpu.slice_from_raw(prim_ptr, prim_count) }
        let _ticket = renderer.render_frame(g_vram[0:1048576], prims, mut stage)
        g_renderer = some(move renderer)
    }
}
```

ビルドコマンド:

```sh
slc build --target=wasm32-webgpu src/web_app -O3 -o dist/app.wasm
# => dist/app.wasm と最小ホストブリッジ dist/app.webgpu.mjs を同時出力
```

生成される `dist/app.webgpu.mjs` のコア実装（**毎フレーム JS 配列生成ゼロ・単一コマンドテープ実行・キャッシュ済み `WebAssembly.Memory` ビュー直接参照**）は以下の通りである。

```javascript
// Code generated by `slc build --target=wasm32-webgpu`. Zero per-frame allocations.
const CMD_END = 0, CMD_WRITE_BUF = 1, CMD_BEGIN_COMPUTE = 2, CMD_SET_KERNEL = 3,
      CMD_SET_KERNEL_DYN = 4, CMD_DISPATCH = 5, CMD_END_COMPUTE = 6,
      CMD_COPY_BUF = 7, CMD_PRESENT_BUF = 8, CMD_COPY_READBACK = 9;

export async function bootSilicaWebGpu(wasmUrl) {
  if (!navigator.gpu) throw new Error('WebGPU is not supported in this browser');
  const adapter = await navigator.gpu.requestAdapter({ powerPreference: 'high-performance' });
  if (!adapter) throw new Error('No WebGPU adapter found');
  const device = await adapter.requestDevice({ requiredLimits: adapter.limits });
  const queue = device.queue;

  // 世代付きハンドルテーブル (index 0 は null 番兵, index 1 は事前解決済み default Device)
  const handles = [null, { device, queue }];
  const freeIds = [];
  const allocHandle = (obj) => { const id = freeIds.length ? freeIds.pop() : handles.length; handles[id] = obj; return id; };
  const dropHandle  = (id)  => { const obj = handles[id]; handles[id] = null; freeIds.push(id); return obj; };

  let memory = null;
  let u8 = null, u32 = null;
  // memory.grow 発生時 (byteLength === 0) のみ TypedArray ビューを再張替え (通常フレームは 0 alloc!)
  const syncViews = () => {
    if (!u8 || u8.byteLength === 0) {
      u8  = new Uint8Array(memory.buffer);
      u32 = new Uint32Array(memory.buffer);
    }
  };

  const imports = {
    slc_gpu: {
      // Wasm 線形メモリ上のコマンドテープを 1 回の FFI 呼び出しで一括デコード & Submit!
      submit_tape(devId, tapeBytePtr, tapeWordLen) {
        syncViews();
        const { device, queue } = handles[devId];
        const enc = device.createCommandEncoder();
        let pass = null;
        let i = tapeBytePtr >>> 2;
        const end = i + tapeWordLen;

        while (i < end) {
          const op = u32[i++];
          switch (op) {
            case CMD_WRITE_BUF: {
              const buf = handles[u32[i++]];
              const dstOff = u32[i++];
              const srcPtr = u32[i++];
              const byteLen = u32[i++];
              // 5 引数 writeBuffer: Wasm 線形メモリから直接転送、中間 TypedArray 生成ゼロ!
              queue.writeBuffer(buf, dstOff, u8, srcPtr, byteLen);
              break;
            }
            case CMD_BEGIN_COMPUTE:
              pass = enc.beginComputePass();
              break;
            case CMD_SET_KERNEL: {
              const ks = handles[u32[i++]];
              const kIdx = u32[i++];
              pass.setPipeline(ks.pipes[kIdx]);
              pass.setBindGroup(0, ks.group);
              break;
            }
            case CMD_SET_KERNEL_DYN: {
              const ks = handles[u32[i++]];
              const kIdx = u32[i++];
              const dynOffWordIdx = i++; // テープ上の u32 スロット自体を直接参照!
              pass.setPipeline(ks.pipes[kIdx]);
              // 5 引数 setBindGroup: JS Array `[(k * stride)]` の毎ディスパッチ確保が完全にゼロ!
              pass.setBindGroup(0, ks.group, u32, dynOffWordIdx, 1);
              break;
            }
            case CMD_DISPATCH:
              pass.dispatchWorkgroups(u32[i++], u32[i++], u32[i++]);
              break;
            case CMD_END_COMPUTE:
              pass.end();
              pass = null;
              break;
            case CMD_COPY_BUF: {
              const src = handles[u32[i++]], srcOff = u32[i++];
              const dst = handles[u32[i++]], dstOff = u32[i++], len = u32[i++];
              enc.copyBufferToBuffer(src, srcOff, dst, dstOff, len);
              break;
            }
            case CMD_PRESENT_BUF: {
              const blit = handles[u32[i++]], surfCtx = handles[u32[i++]];
              const view = surfCtx.getCurrentTexture().createView();
              const rpass = enc.beginRenderPass({
                colorAttachments: [{ view, loadOp: 'clear', storeOp: 'store', clearValue: { r: 0, g: 0, b: 0, a: 1 } }],
              });
              rpass.setPipeline(blit.pipe);
              rpass.setBindGroup(0, blit.group);
              rpass.draw(3);
              rpass.end();
              break;
            }
            case CMD_COPY_READBACK: {
              const src = handles[u32[i++]], srcOff = u32[i++];
              const stageBuf = handles[u32[i++]], byteLen = u32[i++];
              const dstWasmPtr = u32[i++], statusWasmPtr = u32[i++];
              enc.copyBufferToBuffer(src, srcOff, stageBuf, 0, byteLen);
              queue.submit([enc.finish()]);
              // 非同期 mapAsync 完了時に Wasm 線形メモリへ 1 回で直接展開して即 unmap
              stageBuf.mapAsync(GPUMapMode.READ, 0, byteLen).then(() => {
                syncViews();
                u8.set(new Uint8Array(stageBuf.getMappedRange(0, byteLen)), dstWasmPtr);
                stageBuf.unmap();
                u32[statusWasmPtr >>> 2] = 1; // Poll.Ready
              }, () => {
                syncViews();
                u32[statusWasmPtr >>> 2] = 2; // Poll.Failed
              });
              return;
            }
            case CMD_END:
              i = end;
              break;
          }
        }
        queue.submit([enc.finish()]);
      },
      drop_buffer(id) { dropHandle(id)?.destroy(); },
      // create_buffer, create_kernel_set, configure_canvas ... (初期化時のみ呼ばれる低頻度 API)
    },
  };

  const { instance } = await WebAssembly.instantiateStreaming(fetch(wasmUrl), imports);
  memory = instance.exports.memory;
  syncViews();
  instance.exports.app_init();
  return instance.exports;
}
```

#### (B) Flutter / Dart FFI 外部テクスチャ統合 (`@export(flutter)`)

Flutter アプリケーションでは、`ui.decodeImageFromPixels` を一切呼ばず、Silica コアが公開する `texture_id` を Flutter の `Texture(textureId: id)` ウィジェットに渡すだけでゼロコピー GPU 合成が完結する。

```silica
package flutter_host

import emugpu

pub struct EmuCore {
    gs emugpu.GsRenderer
    tex_id i64
}

@export(flutter)
pub fn emu_create(width u32, height u32) *mut EmuCore { ... }

@export(flutter)
pub fn emu_texture_id(core *const EmuCore) i64 = unsafe { core->tex_id }

@export(flutter)
pub fn emu_step_frame(core *mut EmuCore) { ... } // present_buffer が IOSurface / AHardwareBuffer を直接更新

@export(flutter)
pub fn emu_destroy(core *mut EmuCore) { ... }    // slc_drop_EmuCore が全 GPU リソースを決定的解放
```

---

## 5. コンパイラ・ランタイム実装アーキテクチャとロードマップ

### 5.1 コンパイラパイプライン拡張 (`Stage 0` & `self/`) と固定点決定論

Silica のセルフホスト固定点契約（`docs/SELF_HOST_CONTRACTS.md`: `slc1 == slc2` のバイト単位完全一致、`Map` バケット直接走査の禁止）を維持したまま、以下の最小拡張で `std.gpu` を実装する。

1. **パッケージ解決と組み込み型統合**:
   `import std.gpu` 宣言時、コンパイラは組み込み `std/gpu/*.slc`（または `ResKind.GpuOp` イントリンシック群）を辞書順で決定論的にロードする。`Buffer[T]`, `Ring[T]`, `ParamRing[T]`, `Lease[T]`, `ReadbackRing[T]`, `MappedRead[T]` 等は既存のユーザー定義ジェネリクス (`[T]`) 単相化パイプライン (`internal/hir/mono.go` / `self/checker.slc`) をそのまま活用し、挿入順 `List` で特殊化を生成する。
2. **`@gpu_layout(storage | uniform)` チェッカパス (`E0501`)**:
   `types.slc` / `checker.slc` に `verify_gpu_pod(tid u32, is_uniform bool)` を追加。全フィールドの C オフセット・アラインメントと WGSL `std430`/`uniform` オフセット・アラインメントを同時計算し、1 バイトでも不一致があれば `E0501` を発行する。
3. **`borrowck` の第2級借用抽出の拡張 (~15 行)**:
   `internal/borrowck/borrowck.go`（および Stage 2 `self/borrowck.slc`）の `extractLocalBorrow` において、既存の `List.as_slice` / `String.as_bytes` と同様に、「レシーバ (`self` / `mut self`) から第2級スライス (`[]T` / `mut []T`) を返すメソッド（`Lease.slice`, `MappedRead.slice`）」をレシーバ変数に対する `activeBorrow` として登録する。これにより特別な専用規則を追加することなく `E0301` / `E0302` / `E0305` が自動的に機能する。
4. **CLI ターゲットフラグ拡張**:
   - `slc build <dir> [--gpu=wgpu|dawn]`: Native 実行バイナリ／共有ライブラリ (`--shared`) に `slc_gpu_native.c` と `libwgpu_native.a`（または Dawn `libwebgpu_dawn`）をリンク。
   - `slc build --target=wasm32-webgpu <dir> -o out.wasm`: `clang --target=wasm32 -nostdlib -Wl,--no-entry -Wl,--export-dynamic -Wl,--import-memory`（またはエクスポートメモリ）を呼び出し、`out.wasm` と `out.webgpu.mjs` を出力。
   - `slc bindgen --wgsl <dir> -o types.wgsl`: `@gpu_layout` 構造体の WGSL 定義を出力。

### 5.2 C23 / `--portable-c` / Wasm コマンドテープ ABI と決定的 `drop`

#### 世代付きハンドルと決定的 `drop` の C コード生成

すべての Move GPU リソース型は、生ポインタではなく 64 ビットの**世代付きハンドル (`slc_gpu_handle_t`)** を値として保持する。Silica の既存所有権コード生成（`slc_take_*` による移動元ゼロクリア + スコープ逆順 `slc_drop_*`）と組み合わせることで、二重解放・Use-After-Free・ハンドルリークが構造的に不可能となる。

```c
// C23 / --portable-c 共通ランタイムヘッダ表現
typedef struct {
    uint32_t idx; // 0 は無効ハンドル (slc_take_* によるゼロ化後と一致!)
    uint32_t gen;
} slc_gpu_handle_t;

// 例: gpu.Buffer[GpuPrim] の単相化構造体と自動生成 drop / take
typedef struct {
    slc_gpu_handle_t h;
} gpu_Buffer_GpuPrim;

static inline gpu_Buffer_GpuPrim slc_take_gpu_Buffer_GpuPrim(gpu_Buffer_GpuPrim *p) {
    gpu_Buffer_GpuPrim out = *p;
    p->h.idx = 0;
    p->h.gen = 0;
    return out;
}

static inline void slc_drop_gpu_Buffer_GpuPrim(gpu_Buffer_GpuPrim *p) {
    if (p->h.idx != 0) {
        slc_gpu_rt_drop_buffer(p->h);
        p->h.idx = 0;
        p->h.gen = 0;
    }
}
```

#### Native バックエンド (`runtime/slc_gpu_wgpu.c`) の実装要点
`fnesemu/packages/mp_compute/src/mp_compute.c` で実証された以下の重要な知見を標準ランタイムに組み込む。
- **プロセス寿命 `WGPUInstance` 保持**: Vulkan ローダがバックグラウンドドライバスレッド稼働中にアンロードされて終了時クラッシュする問題を避けるため、`WGPUInstance` はバックエンドマスクごとにプロセス終了まで解放せず保持する。
- **非準拠アダプタ許容とタイムスタンプ正規化**: WSL2 上の `dozen` (Vulkan over D3D12) 等でも動作するよう `WGPUInstanceFlag_AllowUnderlyingNoncompliantAdapter | WGPUInstanceFlag_AutomaticTimestampNormalization` を有効化する。
- **イベント処理ロックと `WGPUSubmissionIndex` ピンポイント待機**: 同一インスタンスを共有する複数デバイス間で `wgpuDevicePoll` / `wgpuInstanceProcessEvents` が競合しないよう軽量ロックで保護し、リードバック待機時は対象コピーの `WGPUSubmissionIndex` のみを待機して後続チャンクの完了を待たない。
- **`MappablePrimaryBuffers` 自動検出**: アダプタが UMA かつ `WGPUNativeFeature_MappablePrimaryBuffers` をサポートする場合、`Ring[T]` を `MAP_WRITE | STORAGE` の単一バッファとして割り当て、非対応の Discrete GPU では永続マップステージングリング + `copyBufferToBuffer` に自動フォールバックする。

#### Wasm バックエンド (`runtime/slc_gpu_wasm.c`) の実装要点
- Wasm 側は最小限のバンプ／フリーリストアロケータと `slc_gpu` インポートモジュール宣言（`__attribute__((import_module("slc_gpu"), import_name("submit_tape")))`）のみで構成され、libc 依存なしで `--portable-c` と `clang --target=wasm32` の双方でクリーンにコンパイルされる。
- `gpu.Encoder` の全メソッド（`kernel_dyn`, `dispatch`, `copy_buffer`, `present_buffer` 等）は Wasm 線形メモリ内の連続 `uint32_t` コマンドテープへの書き込み（数命令のインラインストア）のみで完結し、`dev.submit(move enc)` 時に **1 フレーム 1 回の `submit_tape` Wasm→JS 呼び出し**で全コマンドを発行する。

### 5.3 段階的実装ロードマップ

| フェーズ | マイルストーン | 主な成果物と検証基準 |
| :---: | :--- | :--- |
| **Phase 1** | **コア型・静的検証・Native コンピュート基盤** | `@gpu_layout` (`E0501`) 実装、`borrowck` `Lease.slice` / `MappedRead.slice` 対応、`runtime/slc_gpu_wgpu.c` (`Device`, `Buffer[T]`, `Ring[T]`, `ParamRing[T]`, `KernelSet`, `ReadbackRing[T]`, `DirtyPages`)。ヘッドレスコンピュート E2E テストと ASan/LSan リークゼロ検証。 |
| **Phase 2** | **Wasm WebGPU バックエンド & Direct Canvas Present** | `slc build --target=wasm32-webgpu`、`runtime/slc_gpu_wasm.c` コマンドテープエンコーダ、ゼロアロケーション `<out>.webgpu.mjs` 生成、組み込みフルスクリーン Blit パス (`present_buffer` / `present_texture`) によるブラウザ `<canvas>` ゼロリードバック 60fps 表示。 |
| **Phase 3** | **Native `WGPUSurface` & Flutter External Texture 統合** | Native ウィンドウ `Surface`、`IOSurface` (macOS/iOS) / `AHardwareBuffer` (Android) / `DXGI` (Windows) / `DMA-BUF` (Linux) 共有 `surface_for_flutter`、`slc bindgen --flutter` GPU ハンドル拡張、`slc bindgen --wgsl` 自動生成。 |
| **Phase 4** | **UMA 0コピー最適化・プロファイラ・Stage 2 セルフホスト移植** | `MappablePrimaryBuffers` / ReBAR 直書き最適化、ペイロード 0 コピー非同期サブミットスレッド、`--debug` Error Scope 自動行番号ラベル注入、GPU タイムスタンプ `Metrics.kernels` レポート、および `self/` セルフホストコンパイラへの完全移植（`slc1 == slc2` 固定点維持）。 |

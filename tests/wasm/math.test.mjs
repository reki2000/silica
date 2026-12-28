import { readFile } from 'node:fs/promises';
import assert from 'node:assert/strict';
const env = { slc_write_stdout() {}, slc_write_stderr() {}, slc_exit() { throw new Error('exit'); } };
const { instance, module } = await WebAssembly.instantiate(await readFile(process.argv[2]), { env, math: Math });
const names = WebAssembly.Module.imports(module).filter((i) => i.module === 'math').map((i) => i.name).sort();
assert.deepEqual(names, ['atan2', 'exp', 'pow', 'sin']);
assert.equal(instance.exports.math_check(0.5, 0.5), 0);

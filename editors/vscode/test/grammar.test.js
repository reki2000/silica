"use strict";

const assert = require("node:assert");
const fs = require("node:fs");
const path = require("node:path");
const test = require("node:test");
const oniguruma = require("vscode-oniguruma");
const { INITIAL, Registry, parseRawGrammar } = require("vscode-textmate");

const root = path.join(__dirname, "..");

async function load() {
  await oniguruma.loadWASM(fs.readFileSync(require.resolve("vscode-oniguruma/release/onig.wasm")).buffer);
  const file = path.join(root, "syntaxes/silica.tmLanguage.json");
  const registry = new Registry({
    onigLib: Promise.resolve({
      createOnigScanner: (patterns) => new oniguruma.OnigScanner(patterns),
      createOnigString: (text) => new oniguruma.OnigString(text),
    }),
    loadGrammar: async (scope) => (scope === "source.silica" ? parseRawGrammar(fs.readFileSync(file, "utf8"), file) : null),
  });
  return registry.loadGrammar("source.silica");
}

const grammar = load();

/// Gives the text and the innermost scope of each token, without the spaces.
async function scopes(text) {
  let stack = INITIAL;
  const out = [];
  for (const line of text.split("\n")) {
    const result = (await grammar).tokenizeLine(line, stack);
    stack = result.ruleStack;
    for (const t of result.tokens) {
      const word = line.slice(t.startIndex, t.endIndex);
      if (word.trim()) out.push([word.trim(), t.scopes[t.scopes.length - 1].replace(/\.silica$/, "")]);
    }
  }
  return { out, stack };
}

async function expect(text, wanted) {
  const { out } = await scopes(text);
  for (const [word, scope] of Object.entries(wanted)) {
    const found = out.find((t) => t[0] === word);
    assert.ok(found, `no token \`${word}\` in ${JSON.stringify(out)}`);
    assert.strictEqual(found[1], scope, `scope of \`${word}\``);
  }
}

test("declarations", async () => {
  await expect("import std.thread", { import: "keyword.control.import", "std.thread": "entity.name.namespace" });
  await expect("pub mut fn step(mut bus: Bus) u32 {", {
    pub: "storage.modifier", fn: "storage.type.function", step: "entity.name.function", Bus: "entity.name.type", u32: "support.type.primitive",
  });
  await expect("bitstruct Flags: u8 { z: u1 }", { Flags: "entity.name.type", u1: "support.type.primitive" });
  await expect("error enum IoErr { NotFound }", { error: "storage.type", enum: "storage.type", IoErr: "entity.name.type" });
  await expect("view CpuBus of Machine { mut ram }", { view: "storage.type", of: "keyword.other", mut: "storage.modifier" });
  await expect("const MAX_N u32 = 0xFF", { MAX_N: "variable.other.constant", "0xFF": "constant.numeric.hex" });
  await expect("@repr(c)", { "@repr": "entity.other.attribute-name" });
});

test("contextual words are names elsewhere", async () => {
  await expect("let view = error.as", { view: "variable.other.definition", as: "variable.other.member" });
  await expect("for i, v in items {", { for: "keyword.control", in: "keyword.operator.word" });
  await expect("x.if = 1", { if: "variable.other.member" });
  await expect("inline if x {", { inline: "keyword.control", if: "keyword.control" });
  await expect("let bits(op: 6, imm: i16) = ins", { let: "storage.type", bits: "support.function", 6: "constant.numeric.integer", i16: "support.type.primitive" });
});

test("numbers and ranges", async () => {
  await expect("for i in 0..<10 {", { 0: "constant.numeric.integer", "..<": "keyword.operator", 10: "constant.numeric.integer" });
  await expect("let f = 1.5e3 + 2.u32", { "1.5e3": "constant.numeric.float", 2: "constant.numeric.integer", u32: "support.type.primitive" });
});

test("strings", async () => {
  await expect('os.println("a // b")', { println: "entity.name.function.member", "a // b": "string.quoted.double" });
  await expect('let s = f"x={x:04x} {m["k"]} {{y}}"', { x: "meta.embedded.expression", ":04x": "constant.other.format", k: "string.quoted.double", "{{": "constant.character.escape" });
  await expect("let c = '\\''", { "'\\''": "string.quoted.single" });
});

test("block comments nest", async () => {
  await expect("/* a /* b */ c */ fn", { c: "comment.block", fn: "storage.type" });
});

test("no source of the repository leaves an open string or comment", async () => {
  const dirs = ["self", "stdlib", "examples", "tests/run"].map((d) => path.join(root, "../..", d));
  for (const dir of dirs) {
    for (const name of fs.readdirSync(dir, { recursive: true }).filter((n) => n.endsWith(".slc"))) {
      const { stack } = await scopes(fs.readFileSync(path.join(dir, name), "utf8"));
      assert.strictEqual(stack.depth, 1, name);
    }
  }
});

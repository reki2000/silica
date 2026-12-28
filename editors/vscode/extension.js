"use strict";

const vscode = require("vscode");
const { LanguageClient } = require("vscode-languageclient/node");

let client;

async function start() {
  const command = vscode.workspace.getConfiguration("silica").get("compilerPath") || "slc";
  const next = new LanguageClient(
    "silica",
    "Silica",
    { command, args: ["lsp"] },
    { documentSelector: [{ language: "silica", scheme: "file" }, { language: "silica", scheme: "untitled" }] },
  );
  client = next;
  try {
    await next.start();
  } catch (error) {
    if (client === next) client = undefined;
    const choice = await vscode.window.showErrorMessage(
      `Silica: cannot start \`${command} lsp\`. Install slc v0.7 or later, or set its path. Highlighting works without it.`,
      "Open Settings",
    );
    if (choice) vscode.commands.executeCommand("workbench.action.openSettings", "silica.compilerPath");
  }
}

async function stop() {
  const old = client;
  client = undefined;
  if (old && old.needsStop()) await old.stop();
}

async function restart() {
  await stop();
  await start();
}

function activate(context) {
  context.subscriptions.push(
    vscode.commands.registerCommand("silica.restartServer", restart),
    vscode.workspace.onDidChangeConfiguration((event) => {
      if (event.affectsConfiguration("silica.compilerPath")) restart();
    }),
  );
  start(); // the message about a missing compiler must not delay the activation
}

module.exports = { activate, deactivate: stop };

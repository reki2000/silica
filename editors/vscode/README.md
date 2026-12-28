# Silica for Visual Studio Code

Support for the Silica language (`.slc`).

- Syntax highlighting, also in the `silica` code blocks of Markdown files
- Errors and warnings of the compiler while you type
- Completion, hover with types and comments, go to definition, and the outline
- Formatting, the same as `slc fmt`

Highlighting works alone. The other features need the compiler `slc` v0.7 or later with the command `slc lsp`. The extension starts `slc` from `PATH`, or the program in the setting `silica.compilerPath`. After an update of the compiler, run the command `Silica: Restart Language Server`.

The compiler checks the package of the open file: all files in its directory with the same `package` name, and the packages that they import. In a directory where several files have a `main` function, each file is a program of its own.

## Install

Download the `.vsix` file and the compiler from the [releases](https://github.com/reki2000/silica/releases). Install the extension with "Install from VSIX..." in the Extensions view, or with `code --install-extension <file>`.

To build the extension from the repository:

```sh
cd editors/vscode
npm ci
npx vsce package
code --install-extension silica-0.7.0.vsix
```

When the project is in WSL or on a remote machine, install the extension there, because it runs beside the compiler.

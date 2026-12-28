## Install

**Compiler**: unpack the archive for your system, and add its directory to `PATH`. Keep `stdlib` beside `slc`. `slc build` and `slc run` also need Clang 18 or later at `/usr/bin/clang`. On Windows, `slc build` works only with `--emit-c`.

The programs are not signed. If macOS blocks `slc`, run `xattr -d com.apple.quarantine slc` in its directory.

**VS Code extension**: download `silica-@VERSION@.vsix` and run `code --install-extension silica-@VERSION@.vsix`, or use "Install from VSIX..." in the Extensions view. The extension needs `slc` in `PATH`, or its path in the setting `silica.compilerPath`. Syntax highlighting works without it. VS Code does not update an extension that was installed this way.

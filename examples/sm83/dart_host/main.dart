import 'dart:io';
import 'dart:ffi' as ffi;
import 'sm83_bindings.dart';

void main(List<String> args) {
  if (args.isEmpty) {
    stderr.writeln('Usage: dart run main.dart <path_to_libsm83.so>');
    exit(1);
  }

  final libPath = args[0];
  print('Loading libsm83 from: $libPath');

  final bindings = Sm83Bindings.open(libPath);

  // Use pure dart:ffi + libc calloc/free with zero pub dependencies
  final processLib = ffi.DynamicLibrary.process();
  final calloc = processLib.lookupFunction<
      ffi.Pointer<ffi.Void> Function(ffi.Size, ffi.Size),
      ffi.Pointer<ffi.Void> Function(int, int)>('calloc');
  final free = processLib.lookupFunction<
      ffi.Void Function(ffi.Pointer<ffi.Void>),
      void Function(ffi.Pointer<ffi.Void>)>('free');

  // Test explicit GameBoyHandle creation & disposal
  final gbHandle = GameBoyHandle.create(bindings);
  if (gbHandle.isDisposed) {
    throw StateError('Newly created GameBoyHandle should not be disposed');
  }
  gbHandle.dispose();
  if (!gbHandle.isDisposed) {
    throw StateError('Disposed GameBoyHandle should have isDisposed == true');
  }

  // Now create working GameBoy instance via bindings directly or handle
  final gb = bindings.gbCreate();
  if (gb == ffi.nullptr) {
    throw StateError('gbCreate returned null pointer');
  }

  try {
    // Load ROM program: [0x3E, 0x0F, 0x06, 0x01, 0x80, 0x76]
    // LD A, 0x0F; LD B, 0x01; ADD A, B; HALT
    final romBytes = <int>[0x3E, 0x0F, 0x06, 0x01, 0x80, 0x76];
    final romPtr = calloc(romBytes.length, 1).cast<ffi.Uint8>();
    try {
      for (var i = 0; i < romBytes.length; i++) {
        romPtr[i] = romBytes[i];
      }
      bindings.gbLoadRom(gb, romPtr, romBytes.length);
    } finally {
      free(romPtr.cast<ffi.Void>());
    }

    // Call gbStep 4 times (or until halted / PC == 6)
    for (var step = 0; step < 5; step++) {
      final pc = bindings.gbGetPc(gb);
      if (pc >= 6) break;
      bindings.gbStep(gb);
    }

    final a = bindings.gbGetA(gb);
    final flags = bindings.gbGetFlags(gb);
    final pc = bindings.gbGetPc(gb);

    print('Execution result: a=0x${a.toRadixString(16)}, pc=$pc, flags=0x${flags.toRadixString(16)}');

    if (a != 0x10) {
      throw StateError('Expected A == 0x10, got 0x${a.toRadixString(16)}');
    }
    if ((flags & 0x20) != 0x20) {
      throw StateError('Expected H flag (0x20) to be set, got flags=0x${flags.toRadixString(16)}');
    }
    if ((flags & 0x80) != 0) {
      throw StateError('Expected Z flag (0x80) to be cleared, got flags=0x${flags.toRadixString(16)}');
    }
    if ((flags & 0x10) != 0) {
      throw StateError('Expected C flag (0x10) to be cleared, got flags=0x${flags.toRadixString(16)}');
    }
    if (pc != 6) {
      throw StateError('Expected PC == 6, got $pc');
    }

    // Test gbColorizeRow(indices, palette, outRgba)
    final indicesList = <int>[0, 1, 2, 3, 4, 5, 6, 7, 3, 2, 1, 0, 0, 1, 2, 3];
    final paletteList = <int>[0xFF000000, 0xFF555555, 0xFFAAAAAA, 0xFFFFFFFF];

    final indicesPtr = calloc(indicesList.length, 1).cast<ffi.Uint8>();
    final palettePtr = calloc(paletteList.length * 4, 1).cast<ffi.Uint32>();
    final outRgbaPtr = calloc(indicesList.length * 4, 1).cast<ffi.Uint32>();

    try {
      for (var i = 0; i < indicesList.length; i++) {
        indicesPtr[i] = indicesList[i];
      }
      for (var i = 0; i < paletteList.length; i++) {
        palettePtr[i] = paletteList[i];
      }

      bindings.gbColorizeRow(indicesPtr, palettePtr, outRgbaPtr);

      final out0 = outRgbaPtr[0];
      final out1 = outRgbaPtr[1];
      final out2 = outRgbaPtr[2];
      final out3 = outRgbaPtr[3];
      final out5 = outRgbaPtr[5];

      if (out0 != 0xFF000000) throw StateError('out[0] mismatch: 0x${out0.toRadixString(16)}');
      if (out1 != 0xFF555555) throw StateError('out[1] mismatch: 0x${out1.toRadixString(16)}');
      if (out2 != 0xFFAAAAAA) throw StateError('out[2] mismatch: 0x${out2.toRadixString(16)}');
      if (out3 != 0xFFFFFFFF) throw StateError('out[3] mismatch: 0x${out3.toRadixString(16)}');
      if (out5 != 0xFF555555) throw StateError('out[5] mismatch: 0x${out5.toRadixString(16)}');
    } finally {
      free(indicesPtr.cast<ffi.Void>());
      free(palettePtr.cast<ffi.Void>());
      free(outRgbaPtr.cast<ffi.Void>());
    }

    print('DART_FFI_OK a=0x10 pc=6 flags=0x20');
  } finally {
    bindings.gbDestroy(gb);
  }
}

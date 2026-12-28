import 'dart:ffi' as ffi;
import 'package:flutter/material.dart';
import 'package:flutter/scheduler.dart';
import 'mandelbulb_bindings.dart';

void main() => runApp(const MaterialApp(home: MandelbulbView()));

class MandelbulbView extends StatefulWidget {
  const MandelbulbView({super.key});
  @override
  State<MandelbulbView> createState() => _MandelbulbViewState();
}

class _MandelbulbViewState extends State<MandelbulbView>
    with SingleTickerProviderStateMixin {
  late final ffi.Pointer<Renderer> _renderer;
  late final int _texId;
  late final Ticker _ticker;

  @override
  void initState() {
    super.initState();
    _renderer = mb_create(640, 480);
    _texId = mb_texture_id(_renderer);
    _ticker = createTicker((elapsed) {
      mb_render_frame(_renderer, elapsed.inMicroseconds / 1e6);
    })..start();
  }

  @override
  void dispose() {
    _ticker.dispose();
    mb_destroy(_renderer);
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => Scaffold(
        backgroundColor: Colors.black,
        body: Center(
          child: AspectRatio(
            aspectRatio: 640 / 480,
            child: Texture(textureId: _texId),
          ),
        ),
      );
}

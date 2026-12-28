import 'dart:ffi' as ffi;
import 'package:flutter/material.dart';
import 'package:flutter/scheduler.dart';
import 'boids_bindings.dart';

void main() => runApp(const MaterialApp(home: BoidsView()));

class BoidsView extends StatefulWidget {
  const BoidsView({super.key});
  @override
  State<BoidsView> createState() => _BoidsViewState();
}

class _BoidsViewState extends State<BoidsView>
    with SingleTickerProviderStateMixin {
  static const int _width = 640;
  static const int _height = 480;

  late final ffi.Pointer<SimHandle> _sim;
  late final int _texId;
  late final Ticker _ticker;
  Duration _last = Duration.zero;
  double _attrX = 0.5;
  double _attrY = 0.5;
  double _attrForce = 0.0;

  @override
  void initState() {
    super.initState();
    _sim = boids_create(_width, _height);
    _texId = boids_texture_id(_sim);
    _ticker = createTicker((elapsed) {
      final dt = (elapsed - _last).inMicroseconds / 1e6;
      _last = elapsed;
      boids_step_and_render(_sim, dt, _attrX, _attrY, _attrForce);
    })..start();
  }

  @override
  void dispose() {
    _ticker.dispose();
    boids_destroy(_sim);
    super.dispose();
  }

  void _updatePointer(Offset pos, Size size, double force) {
    _attrX = (pos.dx / size.width).clamp(0.0, 1.0);
    _attrY = (pos.dy / size.height).clamp(0.0, 1.0);
    _attrForce = force;
  }

  @override
  Widget build(BuildContext context) => Scaffold(
        backgroundColor: Colors.black,
        body: Center(
          child: AspectRatio(
            aspectRatio: _width / _height,
            child: LayoutBuilder(
              builder: (context, constraints) {
                final size = constraints.biggest;
                return GestureDetector(
                  onPanStart: (d) => _updatePointer(d.localPosition, size, 0.35),
                  onPanUpdate: (d) => _updatePointer(d.localPosition, size, 0.35),
                  onPanEnd: (_) => _attrForce = 0.0,
                  child: Texture(textureId: _texId),
                );
              },
            ),
          ),
        ),
      );
}

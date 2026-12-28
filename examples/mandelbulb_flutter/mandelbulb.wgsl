// Simple formula, heavy 3D workload:
// 64-step raymarching x 8-iteration Mandelbulb DE + 3D normal lighting per pixel.

struct FrameParams {
    width: u32,
    height: u32,
    time: f32,
    power: f32,
}

@group(0) @binding(0) var out_tex: texture_storage_2d<rgba8unorm, write>;
@group(0) @binding(1) var<uniform> p: FrameParams;

fn de(pos: vec3<f32>, power: f32) -> f32 {
    var z = pos;
    var dr = 1.0;
    var r = 0.0;
    for (var i = 0; i < 8; i++) {
        r = length(z);
        if (r > 2.0) { break; }
        let th = acos(clamp(z.z / r, -1.0, 1.0)) * power;
        let ph = atan2(z.y, z.x) * power;
        dr = pow(r, power - 1.0) * power * dr + 1.0;
        let zr = pow(r, power);
        z = zr * vec3<f32>(sin(th) * cos(ph), sin(ph) * sin(th), cos(th)) + pos;
    }
    return 0.5 * log(r) * r / dr;
}

@compute @workgroup_size(8, 8, 1)
fn main_cs(@builtin(global_invocation_id) gid: vec3<u32>) {
    if (gid.x >= p.width || gid.y >= p.height) { return; }
    let uv = (vec2<f32>(gid.xy) - 0.5 * vec2<f32>(f32(p.width), f32(p.height))) / f32(p.height);
    let ang = p.time * 0.4;
    let ro = vec3<f32>(sin(ang) * 2.6, 0.3 * sin(p.time * 0.3), cos(ang) * 2.6);
    let fwd = normalize(-ro);
    let right = normalize(cross(vec3<f32>(0.0, 1.0, 0.0), fwd));
    let rd = normalize(fwd * 1.6 + right * uv.x + cross(fwd, right) * uv.y);

    var t = 0.0;
    var hit = false;
    for (var s = 0; s < 64; s++) {
        let d = de(ro + rd * t, p.power);
        if (d < 0.0015) { hit = true; break; }
        t += d;
        if (t > 6.0) { break; }
    }

    var col = vec3<f32>(0.04, 0.05, 0.09);
    if (hit) {
        let q = ro + rd * t;
        let e = vec2<f32>(0.002, 0.0);
        let n = normalize(vec3<f32>(
            de(q + e.xyy, p.power) - de(q - e.xyy, p.power),
            de(q + e.yxy, p.power) - de(q - e.yxy, p.power),
            de(q + e.yyx, p.power) - de(q - e.yyx, p.power),
        ));
        let diff = max(dot(n, normalize(vec3<f32>(0.6, 0.8, 0.5))), 0.0);
        col = vec3<f32>(0.15, 0.35, 0.65) + diff * vec3<f32>(0.85, 0.55, 0.35);
    }
    textureStore(out_tex, vec2<i32>(gid.xy), vec4<f32>(col, 1.0));
}

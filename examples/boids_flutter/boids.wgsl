// GPU-side trail accumulation and additive particle splatting.
// Particle positions and velocities are updated on the CPU in Silica (`boids.slc`).

struct Particle {
    x: f32,
    y: f32,
    vx: f32,
    vy: f32,
}

struct FrameParams {
    width: u32,
    height: u32,
    count: u32,
    fade: f32,
}

@group(0) @binding(0) var<storage, read> particles: array<Particle>;
@group(0) @binding(1) var<storage, read_write> trail: array<f32>;
@group(0) @binding(2) var out_tex: texture_storage_2d<rgba8unorm, write>;
@group(0) @binding(3) var<uniform> params: FrameParams;

@compute @workgroup_size(64, 1, 1)
fn splat_cs(@builtin(global_invocation_id) gid: vec3<u32>) {
    if (gid.x >= params.count) { return; }
    let p = particles[gid.x];
    let px = i32(p.x * f32(params.width));
    let py = i32(p.y * f32(params.height));
    if (px < 0 || py < 0 || u32(px) >= params.width || u32(py) >= params.height) { return; }

    let speed = clamp(length(vec2<f32>(p.vx, p.vy)) * 2.2, 0.0, 1.0);
    let r = mix(0.15, 1.00, speed);
    let g = mix(0.55, 0.65, speed);
    let b = mix(1.00, 0.25, speed);

    let base = (u32(py) * params.width + u32(px)) * 4u;
    trail[base + 0u] = min(trail[base + 0u] + r * 0.45, 2.0);
    trail[base + 1u] = min(trail[base + 1u] + g * 0.45, 2.0);
    trail[base + 2u] = min(trail[base + 2u] + b * 0.45, 2.0);
}

@compute @workgroup_size(8, 8, 1)
fn resolve_cs(@builtin(global_invocation_id) gid: vec3<u32>) {
    if (gid.x >= params.width || gid.y >= params.height) { return; }
    let base = (gid.y * params.width + gid.x) * 4u;
    let r = trail[base + 0u] * params.fade;
    let g = trail[base + 1u] * params.fade;
    let b = trail[base + 2u] * params.fade;
    trail[base + 0u] = r;
    trail[base + 1u] = g;
    trail[base + 2u] = b;

    // Simple Reinhard tone mapping into the Flutter external texture.
    let mapped = vec3<f32>(r, g, b) / (vec3<f32>(1.0) + vec3<f32>(r, g, b));
    textureStore(out_tex, vec2<i32>(gid.xy), vec4<f32>(mapped, 1.0));
}

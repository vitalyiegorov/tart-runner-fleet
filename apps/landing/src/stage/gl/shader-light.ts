export const MAX_BOXES = 14;

/** Shared by every surface: the lamp or the moon, soft shadows, and what the lanterns do to their surroundings. */
export const LIGHT = `
precision highp float;
precision highp sampler2DShadow;
#define BOXES ${MAX_BOXES}
uniform sampler2DShadow uShadow;
uniform mat4 uSun;
uniform vec3 uKey;
uniform vec3 uEye;
uniform vec3 uGround;
uniform float uNight;
uniform float uFresh;
uniform float uTime;
uniform vec4 uBoxPlace[BOXES];
uniform vec4 uBoxState[BOXES];
const vec3 LANTERN = vec3(1.0, 0.50, 0.15);

/* In whole numbers: the usual sine gives each graphics chip another noise, and a box then burns unlike its print. */
float hash(vec2 p) {
    highp uvec2 q = uvec2(ivec2(p)) * uvec2(1597334673u, 3812015801u);
    return float((q.x ^ q.y) * 1597334673u) / 4294967295.0;
}
float noise(vec2 p) {
    vec2 i = floor(p), f = fract(p);
    f = f * f * (3.0 - 2.0 * f);
    return mix(mix(hash(i), hash(i + vec2(1, 0)), f.x), mix(hash(i + vec2(0, 1)), hash(i + vec2(1, 1)), f.x), f.y);
}
float fbm(vec2 p) { return noise(p) * 0.55 + noise(p * 2.1 + 7.0) * 0.3 + noise(p * 4.3 + 3.0) * 0.15; }

float lit(vec3 world, float slope) {
    vec4 at = uSun * vec4(world, 1.0);
    vec3 p = at.xyz * 0.5 + 0.5;
    if (any(greaterThan(abs(p.xy - 0.5), vec2(0.495)))) return 1.0;
    float sum = 0.0;
    for (int i = 0; i < 10; i++) {
        float r = sqrt((float(i) + 0.5) / 10.0) * 0.0062, a = float(i) * 2.39996;
        sum += texture(uShadow, vec3(p.xy + r * vec2(cos(a), sin(a)), p.z - 0.0016 - 0.003 * slope));
    }
    return sum / 10.0;
}

/* The boxes are packed to the front, so the first empty one ends the list.
   x: how much ambient light the boxes leave; y: lantern light falling here. */
vec2 around(vec3 world, vec3 normal) {
    float open = 1.0, warm = 0.0;
    for (int i = 0; i < BOXES; i++) {
        vec4 place = uBoxPlace[i], state = uBoxState[i];
        if (state.x < 0.01) break;
        vec2 d = max(abs(world.xz - place.xz) - state.xy, 0.0);
        float rise = max(place.y - world.y, 0.0), out2 = length(vec3(d, rise * 0.8));
        open *= 1.0 - state.w * 0.55 * exp(-out2 * 1.5) * step(world.y, place.y + 0.05);
        vec3 to = vec3(place.x, place.y + min(state.x, state.y) * 0.8, place.z) - world;
        float facing = clamp(dot(normal, normalize(to)) * 0.75 + 0.25, 0.0, 1.0);
        warm += state.z * facing * (0.30 + 0.12 * state.x) / (0.7 + out2 * out2 * 0.55);
    }
    return vec2(open, warm);
}

vec3 encode(vec3 c) {
    c = max(c, 0.0);
    return mix(c * 12.92, 1.055 * pow(c, vec3(1.0 / 2.4)) - 0.055, step(0.0031308, c));
}
/* Leaves dark and middle tones alone and rolls only the brightest ones off. */
vec3 soften(vec3 c) { vec3 over = max(c - 0.8, 0.0); return min(c, 0.8) + 0.2 * (1.0 - exp(-over / 0.2)); }
`;

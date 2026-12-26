import { LIGHT } from './shader-light';

export const SOLID_VERTEX = `
precision highp float;
layout(location = 0) in vec3 aPosition;
layout(location = 1) in vec3 aNormal;
uniform mat4 uView;
uniform vec3 uOrigin;
out vec3 vWorld;
out vec3 vLocal;
out vec3 vNormal;
void main() {
    vLocal = aPosition;
    vWorld = aPosition + uOrigin;
    vNormal = aNormal;
    gl_Position = uView * vec4(vWorld, 1.0);
}`;

export const SOLID_SHADOW = `
precision highp float;
void main() {}`;

/** The machine: turned metal, a cutting mat let into its top, and the two lit rulers. */
export const MACHINE_FRAGMENT = `
${LIGHT}
in vec3 vWorld;
in vec3 vLocal;
in vec3 vNormal;
uniform sampler2D uMat;
uniform vec3 uOrigin;
uniform float uGraphite;
uniform float uIsTray;
out vec4 color;

float panel(vec2 p, vec2 half_, float r) { vec2 q = abs(p) - half_ + r; return length(max(q, 0.0)) + min(max(q.x, q.y), 0.0) - r; }

/* 1 where a box above throws its extent on the ruler. */
vec2 taken(vec2 at) {
    vec2 sum = vec2(0.0);
    for (int i = 0; i < BOXES; i++) {
        vec4 place = uBoxPlace[i], state = uBoxState[i];
        if (state.x < 0.01) break;
        if (abs(place.x - uOrigin.x) > 7.0) continue;
        vec2 gap = state.xy - 0.045 - abs(at - (place.xz - uOrigin.xz));
        sum += smoothstep(0.0, 0.03, gap) * state.w * place.w;
    }
    return min(sum, 1.0);
}

void main() {
    vec3 n = normalize(vNormal);
    vec3 look = normalize(uEye - vWorld);
    float ndl = clamp(dot(n, uKey), 0.0, 1.0);
    float key = ndl > 0.0 ? ndl * lit(vWorld + n * 0.04, 1.0 - ndl) : 0.0;
    vec2 air = around(vWorld, n);
    float sky = 0.5 + 0.5 * n.y;

    vec3 metal = mix(vec3(0.86, 0.89, 0.88), vec3(0.052, 0.062, 0.064), uGraphite);
    float edge = panel(vLocal.xz, vec2(7.28), 1.55);
    bool isTop = n.y > 0.9 && uIsTray < 0.5;
    float brushed = isTop ? 0.5 : fbm(vec2(atan(n.x, n.z) * 3.0 + vLocal.x * 0.4 + vLocal.z * 0.4, vLocal.y * 60.0));
    metal *= 0.96 + 0.08 * brushed;
    vec3 bounce = reflect(-look, n);
    float band = smoothstep(-0.35, 0.75, bounce.y) * 0.6 + 0.55 * exp(-pow((bounce.y - 0.12) * 5.0, 2.0));
    vec3 room = mix(mix(vec3(0.50, 0.55, 0.54), vec3(1.08), band), mix(vec3(0.020, 0.040, 0.041), vec3(0.150, 0.240, 0.240), band), uNight);
    float fresnel = 0.35 + 0.65 * pow(1.0 - clamp(dot(n, look), 0.0, 1.0), 4.0);
    vec3 sun = mix(vec3(0.60, 0.565, 0.50), vec3(0.09, 0.15, 0.155), uNight);
    vec3 c = metal * (room * mix(0.62, 1.0, fresnel) * (0.72 + 0.28 * sky) + sun * key * 0.55);
    c += room * fresnel * 0.12 * uGraphite;
    c += metal * LANTERN * air.y * mix(0.05, 0.16, uNight);

    if (uIsTray > 0.5) c = mix(c, c * 0.55, step(0.9, n.y) * (1.0 - smoothstep(-0.02, 0.0, panel(vLocal.xz, vec2(2.35, 3.05), 0.2))));

    if (isTop) {
        vec2 uv = vLocal.xz / 15.0 + 0.5;
        vec3 art = texture(uMat, uv).rgb;
        float on = 1.0 - smoothstep(-0.012, 0.012, edge);
        vec3 rubber = mix(vec3(0.0, 0.225, 0.150), vec3(0.0, 0.155, 0.118), uNight * 0.7);
        rubber *= 0.93 + 0.10 * noise(vLocal.xz * 48.0) + 0.05 * fbm(vLocal.xz * 0.8);
        vec2 use = taken(vLocal.xz);
        float cpu = art.g * use.x, memory = art.b * use.y, bands = max(cpu, memory);
        vec3 lamp = mix(vec3(0.10, 0.30, 0.28), vec3(0.085, 0.68, 0.45), uFresh);
        vec3 chalk = vec3(0.80, 0.93, 0.87);
        vec3 ambient = mix(vec3(0.62, 0.66, 0.65), vec3(0.095, 0.155, 0.150), uNight);
        float sheen = pow(clamp(dot(reflect(-uKey, n), look), 0.0, 1.0), 18.0) * 0.05;
        vec3 paint = mix(rubber, chalk, art.r * (1.0 - bands) * 0.86);
        vec3 mat_ = paint * (ambient * air.x + sun * key * 1.05) + sheen * sun;
        mat_ += paint * LANTERN * air.y * mix(0.30, 1.15, uNight) + LANTERN * air.y * 0.010;
        float glowing = mix(0.80, 0.95, uNight) * (0.55 + 0.45 * uFresh);
        mat_ = mix(mat_, lamp * glowing, bands * (1.0 - art.r));
        mat_ = mix(mat_, vec3(0.0, 0.06, 0.05), bands * art.r);
        mat_ *= 1.0 - 0.45 * smoothstep(-0.10, 0.0, edge);
        c = mix(c, mat_, on);
    } else if (uIsTray < 0.5) {
        /* A thin status lamp on the front corner: mint with evidence, dark amber without. */
        vec2 face = vec2((vLocal.x - vLocal.z) * 0.7071, vLocal.y + 1.45);
        float lampAt = panel(face, vec2(0.62, 0.055), 0.055);
        if (vLocal.x + vLocal.z > 9.0) {
            vec3 tone = mix(vec3(0.55, 0.16, 0.02), vec3(0.09, 0.80, 0.52), uFresh);
            c = mix(c, tone * 1.1, 1.0 - smoothstep(-0.01, 0.015, lampAt));
            c += tone * exp(-max(lampAt, 0.0) * 5.0) * mix(0.03, 0.12, uNight);
        }
    }
    color = vec4(encode(soften(c)), 1.0);
}`;

/** The table is the page itself: exactly its colour, plus shadow and lantern light. */
export const FLOOR_FRAGMENT = `
${LIGHT}
in vec3 vWorld;
in vec3 vLocal;
in vec3 vNormal;
uniform vec4 uSlabs[2];
out vec4 color;
void main() {
    float shade = 1.0, far = 1e3;
    for (int i = 0; i < 2; i++) {
        if (uSlabs[i].w < 0.01) continue;
        vec2 q = abs(vWorld.xz - uSlabs[i].xz) - 7.5 + 2.0;
        float d = max(length(max(q, 0.0)) - 2.0, 0.0);
        far = min(far, d);
        shade *= 1.0 - uSlabs[i].w * (0.42 * exp(-d * 0.9) + 0.16 * exp(-d * 0.22));
    }
    /* No shadow and hardly any lantern light reaches the open table. */
    float key = far < 11.0 ? lit(vWorld + vec3(0, 0.02, 0), 0.2) : 1.0;
    vec2 air = around(vWorld, vec3(0, 1, 0));
    vec3 c = uGround * mix(1.0, shade, mix(0.85, 0.75, uNight)) * mix(1.0, key, mix(0.20, 0.30, uNight));
    float fade = exp(-dot(vWorld.xz, vWorld.xz) * 0.0035);
    c += LANTERN * air.y * mix(0.02, 0.055, uNight) * fade;
    float grain = (hash(gl_FragCoord.xy) - 0.5) / 255.0;
    color = vec4(encode(c) + grain, 1.0);
}`;

import { LABEL_GRID } from '../labels';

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
uniform sampler2D uPrint;
uniform float uName;
uniform vec3 uOrigin;
uniform float uGraphite;
uniform float uIsTray;
out vec4 color;

float panel(vec2 p, vec2 half_, float r) { vec2 q = abs(p) - half_ + r; return length(max(q, 0.0)) + min(max(q.x, q.y), 0.0) - r; }

/* xy: 1 where a box throws its extent on the ruler. z: that row and column of the mat, which no other job can use.
   w: the same band for the moment it is taken and while it is given back. */
vec4 taken(vec2 at) {
    vec4 sum = vec4(0.0);
    for (int i = 0; i < BOXES; i++) {
        vec4 place = uBoxPlace[i], state = uBoxState[i];
        if (state.x < 0.01) break;
        vec2 rel = place.xz - uOrigin.xz, off = at - rel;
        if (abs(rel.x) > 7.0 || abs(rel.y) > 7.0) continue;
        vec2 inside = smoothstep(0.0, 0.03, state.xy - 0.045 - abs(off)) * state.w * place.w;
        vec2 whole = step(abs(off), state.xy + 0.01) * state.w * place.w;
        float band = max(whole.x, whole.y);
        sum += vec4(inside, band, band * smoothstep(0.55, 1.0, 4.0 * state.z * (1.0 - state.z)));
    }
    return min(sum, 1.0);
}

/* From the corners of each box a chalk line runs to its place on either ruler. */
float reach(vec2 at) {
    float line = 0.0, soft = fwidth(at.x) + fwidth(at.y);
    for (int i = 0; i < BOXES; i++) {
        vec4 place = uBoxPlace[i], state = uBoxState[i];
        if (state.x < 0.01) break;
        vec2 rel = place.xz - uOrigin.xz, off = at - rel;
        if (abs(rel.x) > 7.0 || abs(rel.y) > 7.0) continue;
        vec2 near = 1.0 - smoothstep(0.02, 0.02 + soft, abs(abs(off) - state.xy));
        line = max(line, max(near.x * step(0.0, off.y), near.y * step(0.0, off.x)) * state.w * step(0.98, place.w));
    }
    return line;
}

/* What is cut into the sides: the owner's name for the machine on one, air slots on the other.
   The second machine wears its name on the side its drawer leaves free. */
float cut(vec3 n) {
    bool isTurned = uGraphite > 0.5;
    float along = n.z > 0.9 ? vLocal.x : -vLocal.z, front = isTurned ? n.x : n.z, flank = isTurned ? n.z : n.x;
    if (front > 0.9) {
        vec2 uv = vec2(along + 2.3, -1.4 - vLocal.y) / 6.2 + vec2(0.5, 0.453);
        if (abs(uv.x - 0.5) > 0.42 || abs(uv.y - 0.453) > 0.12) return 1.0;
        /* Seen from above it would only be a sliver. */
        return 1.0 - 0.85 * smoothstep(0.18, 0.32, dot(n, normalize(uEye - vWorld))) * texture(uPrint, (vec2(mod(mod(uName, 32.0), ${LABEL_GRID.columns}.0), floor(mod(uName, 32.0) / ${LABEL_GRID.columns}.0)) + uv) / vec2(${LABEL_GRID.columns}.0, ${LABEL_GRID.rows}.0)).r;
    }
    if (flank > 0.9 && along > -0.4 && along < 5.2) {
        vec2 at = vec2(mod(along, 0.4) - 0.2, vLocal.y + 1.4);
        return 1.0 - 0.72 * (1.0 - smoothstep(-0.015, 0.015, panel(at, vec2(0.075, 0.5), 0.075)));
    }
    return 1.0;
}

void main() {
    vec3 n = normalize(vNormal);
    vec3 look = normalize(uEye - vWorld);
    float ndl = clamp(dot(n, uKey), 0.0, 1.0);
    float key = ndl > 0.0 ? ndl * lit(vWorld + n * 0.04, 1.0 - ndl) : 0.0;
    vec2 air = around(vWorld, n);
    float sky = 0.5 + 0.5 * n.y;

    vec3 metal = mix(vec3(0.80, 0.84, 0.835), mix(vec3(0.052, 0.062, 0.064), vec3(0.16, 0.19, 0.19), uNight), uGraphite);
    float edge = panel(vLocal.xz, vec2(7.28), 1.55);
    bool isTop = n.y > 0.9 && uIsTray < 0.5;
    float brushed = isTop ? 0.5 : fbm(vec2(atan(n.x, n.z) * 3.0 + vLocal.x * 0.4 + vLocal.z * 0.4, vLocal.y * 60.0));
    metal *= 0.95 + 0.10 * brushed;
    vec3 bounce = reflect(-look, n);
    float band = smoothstep(-0.35, 0.75, bounce.y) * 0.6 + 0.55 * exp(-pow((bounce.y - 0.12) * 5.0, 2.0));
    vec3 room = mix(mix(vec3(0.50, 0.55, 0.54), vec3(1.08), band), mix(vec3(0.020, 0.040, 0.041), vec3(0.150, 0.240, 0.240), band), uNight);
    float fresnel = 0.35 + 0.65 * pow(1.0 - clamp(dot(n, look), 0.0, 1.0), 4.0);
    vec3 sun = mix(vec3(0.60, 0.565, 0.50), vec3(0.09, 0.15, 0.155), uNight);
    vec3 c = metal * (room * mix(0.62, 1.0, fresnel) * (0.72 + 0.28 * sky) + sun * key * 0.55);
    c += room * fresnel * 0.12 * uGraphite;
    /* The turned edge catches the light in one thin line. */
    float turned = smoothstep(0.25, 0.6, n.y) * (1.0 - smoothstep(0.75, 0.96, n.y));
    c += turned * mix(vec3(0.30), vec3(0.16, 0.32, 0.29), uNight);
    /* Its sides lose the light toward the table. */
    c *= mix(0.74, 1.05, max(smoothstep(-3.0, -0.4, vLocal.y), uIsTray));
    if (uIsTray < 0.5) c = mix(c, mix(c * 0.1, c + vec3(0.075, 0.135, 0.125), max(smoothstep(0.2, 0.6, uNight), uGraphite)), 1.0 - cut(n));
    c += metal * LANTERN * air.y * mix(0.05, 0.16, uNight);

    if (uIsTray > 0.5) c = mix(c, c * 0.55, step(0.9, n.y) * (1.0 - smoothstep(-0.02, 0.0, panel(vLocal.xz, vec2(4.05, 2.65), 0.2))));

    if (isTop) {
        vec2 uv = vLocal.xz / 15.0 + 0.5;
        vec3 art = texture(uMat, uv).rgb;
        float on = 1.0 - smoothstep(-0.012, 0.012, edge);
        vec3 rubber = mix(vec3(0.0, 0.225, 0.150), vec3(0.0, 0.155, 0.118), uNight * 0.7);
        rubber = mix(vec3(dot(rubber, vec3(0.30, 0.62, 0.08))) * 0.8, rubber, 0.12 + 0.88 * uFresh);
        rubber *= 0.93 + 0.10 * noise(vLocal.xz * 48.0) + 0.05 * fbm(vLocal.xz * 0.8);
        vec4 use = taken(vLocal.xz);
        float field = 1.0 - smoothstep(6.0, 6.04, max(abs(vLocal.x), abs(vLocal.z)));
        float cpu = art.g * use.x * (1.0 - field), memory = art.b * use.y, bands = max(cpu, memory);
        vec3 lamp = mix(vec3(0.42, 0.45, 0.44), vec3(0.085, 0.68, 0.45), uFresh);
        vec3 chalk = vec3(0.80, 0.93, 0.87);
        vec3 ambient = mix(vec3(0.62, 0.66, 0.65), vec3(0.095, 0.155, 0.150), uNight);
        float sheen = pow(clamp(dot(reflect(-uKey, n), look), 0.0, 1.0), 18.0) * 0.05;
        /* Room that is spoken for falls into shade, so what is left free is the one bright rectangle. */
        float spent = use.z * field;
        rubber *= 1.0 - 0.60 * spent;
        /* The figures turn from chalk to ink at once, so they are never lost between the two. */
        float flip = smoothstep(0.45, 0.55, bands);
        vec3 paint = mix(rubber, chalk, art.r * (1.0 - flip) * mix(1.0, 0.12 + 0.88 * art.g, spent) * 0.86);
        paint = mix(paint, chalk, 0.42 * reach(vLocal.xz) * field);
        vec3 mat_ = paint * (ambient * air.x + sun * key * 1.05) + sheen * sun;
        mat_ += paint * LANTERN * air.y * mix(1.25, 1.15, uNight) + LANTERN * air.y * mix(0.030, 0.010, uNight);
        float glowing = mix(0.80, 0.95, uNight) * (0.55 + 0.45 * uFresh);
        mat_ = mix(mat_, lamp * glowing, bands * (1.0 - art.r));
        mat_ = mix(mat_, vec3(0.0, 0.06, 0.05), flip * art.r);
        mat_ += vec3(0.02, 0.22, 0.15) * use.w * field;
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
uniform vec4 uSlabs[2];
out vec4 color;
void main() {
    float shade = 1.0, far = 1e3;
    for (int i = 0; i < 2; i++) {
        if (uSlabs[i].w < 0.01) continue;
        vec2 q = abs(vWorld.xz - uSlabs[i].xz) - 7.5 + 2.0;
        float d = max(length(max(q, 0.0)) - 2.0, 0.0);
        far = min(far, d);
        shade *= 1.0 - uSlabs[i].w * (0.42 * exp(-d * 0.9) + 0.16 * exp(-d * 0.22) * (1.0 - smoothstep(2.0, 8.0, d)));
    }
    /* No shadow and hardly any lantern light reaches the open table. */
    float key = far < 11.0 ? lit(vWorld + vec3(0, 0.02, 0), 0.2) : 1.0;
    vec2 air = around(vWorld, vec3(0, 1, 0));
    vec3 c = uGround * mix(1.0, shade, mix(0.95, 0.75, uNight)) * mix(1.0, key, mix(0.20, 0.30, uNight));
    float fade = exp(-dot(vWorld.xz, vWorld.xz) * 0.007);
    c += LANTERN * air.y * mix(0.045, 0.055, uNight) * fade;
    float grain = (hash(gl_FragCoord.xy) - 0.5) / 255.0;
    color = vec4(encode(c) + grain, 1.0);
}`;

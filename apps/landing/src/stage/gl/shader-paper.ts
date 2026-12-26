import { LABEL_GRID } from '../labels';

import { LIGHT } from './shader-light';

const GRID = `vec2(${LABEL_GRID.columns}.0, ${LABEL_GRID.rows}.0)`;

/**
 * Folds a flat sheet into a box. Panel 0 is the lid with the label; panels 1 to 4
 * hinge down from its edges, and panel 5, the base, hinges from panel 1.
 */
export const PAPER_VERTEX = `
precision highp float;
layout(location = 0) in vec3 aPosition;
layout(location = 2) in vec4 aData;
layout(location = 3) in vec4 iPlace;
layout(location = 4) in vec4 iSize;
layout(location = 5) in vec4 iState;
uniform mat4 uView;
uniform float uTall;
/* How many pixels of the page one unit takes here. */
flat out float vScale;
out vec3 vWorld;
out vec3 vLocal;
out vec3 vNormal;
out vec2 vPanel;
flat out vec4 vSize;
flat out vec4 vState;
flat out float vFace;
flat out float vSide;
const float CARD = 0.035;
const float QUARTER = 1.5707963;

float turnOf(float fold, float start) { float t = clamp((fold - start) / 0.55, 0.0, 1.0); return t * t * (3.0 - 2.0 * t) * QUARTER; }

void main() {
    int face = int(aData.x + 0.5);
    float w = iSize.x, h = iSize.y, d = iSize.z, fold = iState.x;
    vec2 uv = aPosition.xy;
    float side = aPosition.z;
    vec3 p, n;
    if (face == 0) {
        p = vec3((uv.x - 0.5) * w, 0.0, (uv.y - 0.5) * d);
        n = vec3(0, 1, 0);
        vPanel = vec2(w, d);
    } else {
        bool isFront = face == 1 || face == 2 || face == 5;
        float way = (face == 2 || face == 4) ? 1.0 : -1.0;
        vec3 away = isFront ? vec3(0, 0, way) : vec3(way, 0, 0);
        vec3 along = isFront ? vec3(1, 0, 0) : vec3(0, 0, 1);
        float reach = isFront ? d * 0.5 : w * 0.5, span = isFront ? w : d;
        float turn = turnOf(fold, isFront ? 0.0 : 0.14);
        vec3 down = away * cos(turn) - vec3(0, 1, 0) * sin(turn);
        vec3 facing = away * sin(turn) + vec3(0, 1, 0) * cos(turn);
        p = away * reach + along * (uv.x - 0.5) * span;
        vPanel = vec2(span, h);
        if (face == 5) {
            float more = turn + turnOf(fold, 0.4);
            p += down * h;
            down = away * cos(more) - vec3(0, 1, 0) * sin(more);
            facing = away * sin(more) + vec3(0, 1, 0) * cos(more);
            p += down * uv.y * d;
            vPanel = vec2(span, d);
        } else {
            p += down * uv.y * h;
        }
        n = facing;
    }
    float loose = 1.0 - smoothstep(0.0, 0.5, fold);
    p.y += loose * 0.05 * dot(p.xz, p.xz) / max(w + d, 0.5) * 0.35;
    vLocal = p;
    p += n * (side - 1.0) * 0.5 * CARD;
    n *= side;
    p.y += h + CARD;
    float tilt = iState.w;
    mat2 lean = mat2(cos(tilt), -sin(tilt), sin(tilt), cos(tilt));
    p.xy = lean * p.xy; n.xy = lean * n.xy;
    mat2 yaw = mat2(cos(iPlace.w), sin(iPlace.w), -sin(iPlace.w), cos(iPlace.w));
    p.xz = yaw * p.xz; n.xz = yaw * n.xz;
    vWorld = p + iPlace.xyz;
    vNormal = n;
    vSize = iSize;
    vState = iState;
    vFace = aData.x;
    vSide = side;
    vPanel *= uv;
    vec4 middle = uView * vec4(iPlace.xyz, 1.0);
    vScale = 0.5 * uTall * length(vec3(uView[0][1], uView[1][1], uView[2][1])) / middle.w;
    gl_Position = uView * vec4(vWorld, 1.0);
}`;

const BURN = `
in vec3 vLocal;
flat in vec4 vSize;
flat in vec4 vState;
/* Distance to the burning edge: negative has gone, small positive is ember. */
float char_(vec3 p) {
    if (vState.z <= 0.0) return 9.0;
    float reach = 1.0 + 0.25 * vSize.x;
    float climb = clamp(1.0 + p.y / vSize.y, 0.0, 1.0);
    /* The lid goes from its middle outward and the walls from the top down, so nothing is left hanging in the air. */
    float rim = max(abs(p.x) / vSize.x, abs(p.z) / vSize.z) * 2.0;
    float grain = fbm(p.xz * 1.1 / sqrt(reach) + p.y * 0.12) * 0.55 + fbm(p.zy * 2.6 + p.x * 2.0) * 0.05 - 0.16 * (1.0 - rim) * climb;
    return (grain + (1.0 - climb) * 0.6) - (vState.z * 1.55 - 0.12) - 0.7 * smoothstep(0.5, 0.8, vState.z) * (1.0 - climb);
}`;

export const PAPER_SHADOW = `
${LIGHT}
${BURN}
void main() {
    /* A sheet that still waits, flat and high up, casts no shadow: it would only stain what stands below. */
    if (char_(vLocal) < 0.0 || vState.x < 0.02) discard;
}`;

export const PAPER_FRAGMENT = `
${LIGHT}
${BURN}
in vec3 vWorld;
in vec3 vNormal;
in vec2 vPanel;
flat in float vFace;
flat in float vSide;
flat in float vScale;
uniform sampler2D uPrint;
out vec4 color;
/* In pixels of the page, not of the screen. */
const float SMALLEST = 7.0;

/* Ink from the label sheet. The lid carries the shape, the walls the runner label. */
float ink() {
    if (vSide < 0.0) return 0.0;
    float at_ = mod(vSize.w, 32.0);
    vec2 cell = vec2(mod(at_, 4.0), floor(at_ / 4.0));
    vec2 uv;
    float text = 0.0;
    if (vFace < 0.5) {
        float least = min(vSize.x, vSize.z), most = max(vSize.x, vSize.z);
        /* On a long lid the name runs along it, and may be as large as the short side allows. */
        float square = max(least, min(most * 0.62, least * 1.6));
        vec2 at = vPanel - 0.5 * vSize.xz;
        uv = (vSize.z > 1.9 * vSize.x ? vec2(-at.y, at.x) : at) / square + 0.5;
        if (vSize.w < 64.0) {
            vec2 corner = abs(min(vPanel, vSize.xz - vPanel) - 0.115 * least);
            vec2 arm = vec2(0.035, 0.006) * least;
            text = max(1.0 - smoothstep(arm.y * 0.8, arm.y * 1.2, corner.y), 0.0) * step(corner.x, arm.x);
            text = 0.75 * max(text, (1.0 - smoothstep(arm.y * 0.8, arm.y * 1.2, corner.x)) * step(corner.y, arm.x));
        }
        if (all(lessThan(abs(uv - 0.5), vec2(0.49)))) {
            /* The second line is left out where it would be too small to read. */
            float isLine = step(0.64, uv.y) * step(0.066 * square * vScale, SMALLEST);
            text = max(text, texture(uPrint, (cell + uv) / ${GRID}).r * (1.0 - isLine));
        }
    } else if (vFace > 0.5 && vFace < 4.5) {
        float span = vFace < 2.5 ? vSize.x : vSize.z, tall = min(0.62, span * 0.12), wide = tall * 7.0;
        vec2 at = vec2(vFace > 3.5 ? span - vPanel.x : vPanel.x, vPanel.y);
        uv = vec2((at.x - span * 0.08) / wide, (at.y - vSize.y + tall * 1.7) / tall);
        if (uv.x > 0.0 && uv.x < 1.0 && uv.y > 0.0 && uv.y < 1.0) text = texture(uPrint, (cell + vec2(uv.x, 0.857 + uv.y * 0.143)) / ${GRID}).g * step(SMALLEST, 0.52 * tall * vScale);
    }
    return text;
}

void main() {
    float burnt = char_(vLocal);
    float width = max(fwidth(burnt), 0.0001);
    if (burnt < -width) discard;
    vec3 n = normalize(vNormal);
    vec2 span = vFace < 0.5 ? vSize.xz : vec2(vFace < 2.5 || vFace > 4.5 ? vSize.x : vSize.z, vFace > 4.5 ? vSize.z : vSize.y);
    vec2 edge = min(vPanel, span - vPanel);
    float rim = min(edge.x, edge.y);
    float kind = floor(vSize.w / 32.0);

    float fibre = fbm(vPanel * vec2(9.0, 26.0)) * 0.5 + fbm(vPanel * vec2(34.0, 12.0) + 9.0) * 0.5;
    vec3 stock = kind > 0.5 ? vec3(0.93, 0.925, 0.89) : vec3(0.70, 0.89, 0.81);
    if (kind > 1.5) stock = vec3(0.60, 0.40, 0.235);
    stock *= 0.95 + 0.09 * fibre;
    float mark = ink();
    vec3 printed = mix(stock, vec3(0.012, 0.075, 0.066), mark * 0.92);
    /* The cut edge of the card, and the crease where two panels meet. */
    printed *= 1.0 - 0.30 * (1.0 - smoothstep(0.012, 0.045, rim)) - 0.10 * (1.0 - smoothstep(0.0, 0.35, rim));

    /* On the walls: the shade under the lid, and the edge of the tab that is glued behind each corner. */
    if (vFace > 0.5 && vFace < 4.5) {
        printed *= 1.0 - 0.22 * (1.0 - smoothstep(0.01, 0.10, vPanel.y));
        if (vFace < 2.5) printed *= 1.0 - 0.13 * (1.0 - smoothstep(0.0, 0.022 + fwidth(edge.x), abs(edge.x - 0.05 - 0.09 * sqrt(vSize.x))));
    }

    float ndl = dot(n, uKey);
    float key = clamp(ndl, 0.0, 1.0);
    key *= key > 0.0 ? lit(vWorld + n * 0.12, 1.0 - key) : 0.0;
    vec2 air = around(vWorld + n * 0.02, n);
    float sky = 0.5 + 0.5 * n.y;
    vec3 ambient = mix(mix(vec3(0.33, 0.37, 0.36), vec3(0.56, 0.60, 0.60), sky), mix(vec3(0.050, 0.082, 0.080), vec3(0.165, 0.255, 0.245), sky), uNight);
    vec3 sun = mix(vec3(0.60, 0.565, 0.50), vec3(0.11, 0.165, 0.165), uNight);
    /* Light that passes through card from behind. */
    float through = clamp(-ndl, 0.0, 1.0) * 0.14;
    vec3 c = printed * (ambient * mix(1.0, air.x, 0.35) + sun * (key + through));
    c += printed * LANTERN * air.y * mix(0.10, 0.22, uNight);
    if (kind > 1.5) c += printed * vec3(0.55, 0.50, 0.42) * (0.35 + 0.65 * sky) * uNight;

    /* The lantern: a small bulb behind card that is doubled along its folds. */
    float glow = vState.y;
    if (glow > 0.001) {
        vec3 bulb = vec3(0.0, -vSize.y * 0.62, 0.0);
        vec3 toBulb = (vLocal - bulb) / max(min(vSize.x, vSize.z) * 0.5, 0.35);
        float near = 1.0 / (0.55 + dot(toBulb, toBulb) * 0.62);
        float tab = 0.62 + 0.38 * smoothstep(0.05, 0.05 + 0.09 * sqrt(vSize.x), rim);
        float seam = 0.55 + 0.45 * smoothstep(0.0, 0.035, rim);
        float light = glow * near * tab * seam * (0.86 + 0.28 * fibre) * (1.0 - 0.80 * mark);
        vec3 warm = mix(vec3(1.0, 0.33, 0.07), vec3(1.0, 0.72, 0.36), clamp(near * tab * 0.85, 0.0, 1.0));
        c += warm * light * mix(0.78, 1.55, uNight) * (vSide > 0.0 ? 1.0 : 1.4);
        /* By day the bulb cannot outshine the room, so the card itself turns the colour of the light. */
        float core = clamp(near * tab * seam * 0.92, 0.0, 1.0);
        vec3 day = mix(vec3(0.95, 0.60, 0.24), vec3(1.0, 0.925, 0.70), smoothstep(0.05, 0.62, core)) * (0.90 + 0.12 * fibre) * (1.0 - 0.86 * mark);
        /* One wall in the light and one turned away from it, so the box keeps its corners. */
        day *= 1.0 - 0.05 * max(n.z, 0.0) - 0.17 * max(n.x, 0.0);
        c = mix(c, day, glow * (1.0 - uNight) * 0.86);
    }
    /* Without fresh evidence nothing is known, and the stock loses its colour. */
    if (vState.z > 0.0 && vSide < 0.0) c *= mix(1.0, 0.22, smoothstep(0.0, 0.2, vState.z));
    if (burnt < 0.16) {
        float coal = smoothstep(0.16, 0.03, burnt);
        c = mix(c, vec3(0.022, 0.014, 0.010), coal * 0.93);
        float live = 0.004 + 0.05 * smoothstep(0.35, 0.75, noise(vLocal.xz * 1.7 + vLocal.y * 1.3));
        float ember = smoothstep(live, 0.0, burnt) * (0.75 + 0.5 * noise(vLocal.xz * 9.0 + uTime * 3.0));
        c += vec3(2.0, 0.50, 0.08) * ember + vec3(0.5, 0.10, 0.01) * coal * smoothstep(0.13, 0.03, burnt) * 0.5;
    }
    color = vec4(encode(soften(c)), clamp(burnt / width + 0.5, 0.0, 1.0));
}`;

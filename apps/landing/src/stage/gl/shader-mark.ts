import { LABEL_GRID } from '../labels';

/** A footprint drawn on the mat: free room in chalk, or a job that wants room in its own colour. */
export const MARK_VERTEX = `
precision highp float;
layout(location = 0) in vec3 aPosition;
uniform mat4 uView;
uniform vec4 uPlace;
out vec2 vAt;
void main() {
    vAt = aPosition.xz * 0.5 + 0.5;
    vec2 at = uPlace.xy + vec2(vAt.x, vAt.y - 1.0) * uPlace.zw;
    gl_Position = uView * vec4(at.x, 0.03, at.y, 1.0);
}`;

export const MARK_FRAGMENT = `
precision highp float;
in vec2 vAt;
uniform vec4 uPlace;
uniform vec4 uTone;
uniform float uCode;
uniform float uDash;
uniform float uInk;
uniform vec2 uFree;
uniform sampler2D uPrint;
out vec4 color;
void main() {
    vec2 at = vAt * uPlace.zw, rim2 = min(at, uPlace.zw - at);
    float rim = min(rim2.x, rim2.y), along = rim2.x < rim2.y ? at.y : at.x;
    float soft = fwidth(at.x) + fwidth(at.y);
    float line = 1.0 - smoothstep(0.075, 0.075 + soft, rim);
    line *= mix(1.0, smoothstep(-0.08, 0.08, sin(along * 9.4) + 0.25), uDash);
    float hatch = smoothstep(0.80, 0.80 + soft * 4.0, sin((at.x + at.y) * 7.0)) * (1.0 - uDash) * 0.28;
    float text = 0.0;
    if (uCode >= 0.0) {
        float size = min(min(uPlace.z, uPlace.w), 4.4);
        vec2 uv = (at - 0.5 * uPlace.zw) / size + 0.5;
        if (all(lessThan(abs(uv - 0.5), vec2(0.43, 0.40)))) {
            float cell = mod(uCode, 32.0);
            text = texture(uPrint, (vec2(mod(cell, ${LABEL_GRID.columns}.0), floor(cell / ${LABEL_GRID.columns}.0)) + uv) / vec2(${LABEL_GRID.columns}.0, ${LABEL_GRID.rows}.0)).r;
        }
    }
    float ink = max(max(line, hatch), text * 0.9 * uInk);
    /* A wish keeps its outline only where it fits; what sticks out of the free room is what stops it. */
    if (uDash < 0.5 && (uPlace.z > uFree.x + 0.1 || uPlace.w > uFree.y + 0.1)) {
        float over = step(uFree.x, at.x) + step(at.y, uPlace.w - uFree.y);
        if (over < 0.5) discard;
        ink = max(ink, 0.34);
    }
    color = vec4(uTone.rgb, max(ink, 0.07 * (1.0 - uDash)) * uTone.a);
}`;

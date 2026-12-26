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
uniform vec3 uLetter;
uniform float uCode;
/* 0: filled. 1: dashed. 2: only the words. */
uniform float uEdge;
uniform float uInk;
uniform vec2 uFree;
uniform sampler2D uPrint;
out vec4 color;
void main() {
    float dash = min(uEdge, 1.0);
    vec2 at = vAt * uPlace.zw, rim2 = min(at, uPlace.zw - at);
    float rim = min(rim2.x, rim2.y), along = rim2.x < rim2.y ? at.y : at.x;
    float soft = fwidth(at.x) + fwidth(at.y);
    float weight = mix(0.11, 0.075, dash), line = 1.0 - smoothstep(weight, weight + soft, rim);
    line *= mix(1.0, smoothstep(-0.08, 0.08, sin(along * 9.4) + 0.25), dash) * step(uEdge, 1.5);
    /* What of this job sticks out of the free room. That part is what stops it, and there its name is printed. */
    bool isWide = dash < 0.5 && uPlace.z > uFree.x + 0.1, isDeep = dash < 0.5 && uPlace.w > uFree.y + 0.1;
    vec2 from = vec2(isWide ? uFree.x : 0.0, 0.0), to = vec2(uPlace.z, isDeep ? uPlace.w - uFree.y : uPlace.w);
    float text = 0.0, quiet = 0.0;
    float size = min(min(to.x - from.x, to.y - from.y), 4.4);
    /* A strip too narrow to print on stays blank: the words beside the picture say it. */
    if (uCode >= 0.0 && size > 2.4) {
        vec2 uv = (at - 0.5 * (from + to)) / size + 0.5;
        /* The grid steps back behind the words. */
        vec2 off = abs(uv - vec2(0.5, 0.55)) - vec2(0.34, 0.16);
        quiet = 1.0 - smoothstep(0.0, 0.12, length(max(off, 0.0)));
        if (all(lessThan(abs(uv - 0.5), vec2(0.43, 0.40)))) {
            float cell = mod(uCode, 32.0);
            text = texture(uPrint, (vec2(mod(cell, ${LABEL_GRID.columns}.0), floor(cell / ${LABEL_GRID.columns}.0)) + uv) / vec2(${LABEL_GRID.columns}.0, ${LABEL_GRID.rows}.0)).r;
        }
    }
    float fill = (0.32 + 0.30 * quiet) * (1.0 - dash);
    if (isWide || isDeep) {
        if (at.x < uFree.x && at.y > uPlace.w - uFree.y) discard;
        fill = 0.16 + 0.16 * smoothstep(0.0, soft * 3.0, sin((at.x + at.y) * 8.0));
    }
    float letter = text * 0.94 * uInk;
    color = vec4(mix(uTone.rgb, uLetter, letter), max(max(line, fill), letter) * uTone.a);
}`;

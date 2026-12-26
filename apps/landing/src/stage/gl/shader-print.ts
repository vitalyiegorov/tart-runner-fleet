import { LABEL_GRID, MATERIAL, STRIP_FROM } from '../labels';

const COLUMNS = `${LABEL_GRID.columns}.0`;

/** Reads the sheet of printed labels: the cell a code names, at `uv` within it. */
export const PRINT = `
uniform sampler2D uPrint;
/* Which stock it is printed on: 0 Linux, 1 macOS, 2 kraft, 3 none. */
float stockOf(float code) { return floor(code / ${MATERIAL}.0); }
vec4 printed(float code, vec2 uv) {
    float cell = mod(code, ${MATERIAL}.0);
    return texture(uPrint, (vec2(mod(cell, ${COLUMNS}), floor(cell / ${COLUMNS})) + uv) / vec2(${COLUMNS}, ${LABEL_GRID.rows}.0));
}
/* The strip along the bottom of a cell, with the runner label. */
float strip(float code, vec2 uv) { return printed(code, vec2(uv.x, mix(${STRIP_FROM}, 1.0, uv.y))).g; }`;

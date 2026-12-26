import { LABEL_GRID } from '../labels';

const COLUMNS = `${LABEL_GRID.columns}.0`;

/** Reads the sheet of printed labels: the cell a code names, at `uv` within it. */
export const PRINT = `
uniform sampler2D uPrint;
vec4 printed(float code, vec2 uv) {
    float cell = mod(code, 32.0);
    return texture(uPrint, (vec2(mod(cell, ${COLUMNS}), floor(cell / ${COLUMNS})) + uv) / vec2(${COLUMNS}, ${LABEL_GRID.rows}.0));
}`;

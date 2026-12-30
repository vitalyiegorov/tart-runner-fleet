import { tune } from './gl/texture';
import { STORY_SHEETS } from './shapes';

import type { Sheet, Stock } from './shapes';

const CELL = 512;
const COLUMNS = 4;
const ROWS = 5;
/** Where in a cell the strip with the runner label begins. */
export const STRIP_FROM = 0.857;
const STRIP = STRIP_FROM * CELL;
const STOCKS: readonly Stock[] = ['linux', 'mac', 'kraft', 'none'];
/** Above this many the material is packed, below it the cell. */
export const MATERIAL = 32;

const NAME = { size: 220, width: 400 };

const RED = '#f00';
const GREEN = '#0f0';

export const LABEL_GRID = { columns: COLUMNS, rows: ROWS } as const;

/** The font family behind one of the page's font tokens. */
export const family = (name: string): string => getComputedStyle(document.body).getPropertyValue(name).trim();

/** From the middle of a line down to its baseline. Browsers disagree on `middle`, and the live lettering must lie on the printed one. */
export const middle = (size: number): number => size * 0.274;

/** The largest size, up to the usual one, at which a name stays on its sheet. */
const fit = (pen: CanvasRenderingContext2D, text: string, font: (size: number) => string): number => {
    pen.font = font(NAME.size);
    const taken = pen.measureText(text).width;
    const size = taken > NAME.width ? (NAME.size * NAME.width) / taken : NAME.size;
    pen.font = font(size);
    return size;
};

/** The large name in red, the runner label strip in green. */
const drawSheet = (pen: CanvasRenderingContext2D, { name, label, stock }: Sheet) => {
    const display = family('--font-display');
    const mono = family('--font-geist-mono');
    pen.globalCompositeOperation = 'source-over';
    pen.fillStyle = '#000';
    pen.fillRect(0, 0, CELL, CELL);
    pen.globalCompositeOperation = 'lighter';
    pen.fillStyle = RED;
    pen.textAlign = 'center';
    const nameSize = fit(pen, name, size => `800 ${size}px ${display}`);
    pen.fillText(name, CELL / 2, 232 + middle(nameSize));
    if (stock === 'linux' || stock === 'mac') {
        const [cpu = '', memory = ''] = name.split('×');
        pen.font = `600 34px ${mono}`;
        pen.fillText(`${cpu} CPU · ${memory} GiB`, CELL / 2, 370 + middle(34));
    } else {
        const size = Math.min(112, 660 / Math.max(label.length, 1));
        pen.font = `600 ${size}px ${mono}`;
        pen.fillText(label, CELL / 2, 362 + middle(size));
    }
    pen.fillStyle = GREEN;
    pen.textAlign = 'left';
    pen.font = `600 38px ${mono}`;
    pen.fillText(label, 4, STRIP + (CELL - STRIP) / 2 + middle(38), CELL - 8);
};

const keyOf = ({ name, label }: Sheet): string => `${name} ${label}`;

export interface Labels {
    /** The number the shader reads: which cell is printed, and on which stock. */
    readonly codeOf: (sheet: Sheet) => number;
}

/** A sheet of labels on the GPU. New ones are printed when first needed, over the one used longest ago. */
export const createLabels = (gl: WebGL2RenderingContext, texture: WebGLTexture): Labels => {
    const canvas = document.createElement('canvas');
    canvas.width = CELL;
    canvas.height = CELL;
    const pen = canvas.getContext('2d');
    if (pen === null) {
        throw new Error('No 2D canvas for the printed labels');
    }
    const cells = new Map<string, number>();

    const print = (sheet: Sheet): number => {
        const [oldest] = cells;
        const cell = cells.size < COLUMNS * ROWS || oldest === undefined ? cells.size : oldest[1];
        if (oldest !== undefined && cells.size >= COLUMNS * ROWS) {
            cells.delete(oldest[0]);
        }
        drawSheet(pen, sheet);
        gl.activeTexture(gl.TEXTURE1);
        gl.bindTexture(gl.TEXTURE_2D, texture);
        gl.texSubImage2D(
            gl.TEXTURE_2D,
            0,
            (cell % COLUMNS) * CELL,
            Math.floor(cell / COLUMNS) * CELL,
            CELL,
            CELL,
            gl.RG,
            gl.UNSIGNED_BYTE,
            canvas
        );
        return cell;
    };

    STORY_SHEETS.forEach(sheet => {
        cells.set(keyOf(sheet), print(sheet));
    });
    gl.generateMipmap(gl.TEXTURE_2D);

    return {
        codeOf: sheet => {
            const key = keyOf(sheet);
            let cell = cells.get(key);
            if (cell === undefined) {
                cell = print(sheet);
                gl.generateMipmap(gl.TEXTURE_2D);
            }
            /* Moved to the end: a map remembers the order, so the first is the oldest. */
            cells.delete(key);
            cells.set(key, cell);
            return cell + STOCKS.indexOf(sheet.stock) * MATERIAL;
        }
    };
};

export const createLabelTexture = (gl: WebGL2RenderingContext): WebGLTexture => {
    const texture = gl.createTexture();
    gl.bindTexture(gl.TEXTURE_2D, texture);
    gl.texStorage2D(gl.TEXTURE_2D, 6, gl.RG8, CELL * COLUMNS, CELL * ROWS);
    return tune(gl, texture);
};

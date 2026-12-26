import { tune } from './gl/texture';

import type { Sheet, Stock } from './shapes';

const CELL = 512;
const COLUMNS = 4;
const ROWS = 5;
const STRIP = 0.857 * CELL;
const STOCKS: readonly Stock[] = ['linux', 'mac', 'kraft', 'none'];
/** Above this many the material is packed, below it the cell. */
const MATERIAL = 32;

const NAME = { size: 220, width: 400 };

const RED = '#f00';
const GREEN = '#0f0';

export const LABEL_GRID = { columns: COLUMNS, rows: ROWS } as const;

const family = (name: string): string => getComputedStyle(document.body).getPropertyValue(name).trim();

/** The largest size, up to the usual one, at which a name stays inside its marks. */
const fit = (pen: CanvasRenderingContext2D, text: string, font: (size: number) => string) => {
    pen.font = font(NAME.size);
    const taken = pen.measureText(text).width;
    pen.font = font(taken > NAME.width ? (NAME.size * NAME.width) / taken : NAME.size);
};

const drawMarks = (pen: CanvasRenderingContext2D) => {
    pen.lineWidth = 5;
    for (const [x, y] of [
        [58, 58],
        [454, 58],
        [58, 454],
        [454, 454]
    ] as const) {
        pen.beginPath();
        pen.moveTo(x - 18, y);
        pen.lineTo(x + 18, y);
        pen.moveTo(x, y - 18);
        pen.lineTo(x, y + 18);
        pen.stroke();
    }
};

/** The large name and its register marks in red, the runner label strip in green. */
const drawSheet = (pen: CanvasRenderingContext2D, { name, label, stock }: Sheet) => {
    const display = family('--font-display');
    const mono = family('--font-geist-mono');
    pen.globalCompositeOperation = 'source-over';
    pen.fillStyle = '#000';
    pen.fillRect(0, 0, CELL, CELL);
    pen.globalCompositeOperation = 'lighter';
    pen.fillStyle = RED;
    pen.strokeStyle = RED;
    pen.textAlign = 'center';
    pen.textBaseline = 'middle';
    fit(pen, name, size => `800 ${size}px ${display}`);
    pen.fillText(name, CELL / 2, 232);
    if (stock === 'linux' || stock === 'mac') {
        const [cpu = '', memory = ''] = name.split('×');
        pen.font = `600 34px ${mono}`;
        pen.fillText(`${cpu} CPU · ${memory} GiB`, CELL / 2, 370);
        drawMarks(pen);
    } else {
        pen.font = `600 80px ${mono}`;
        pen.fillText(label, CELL / 2, 370);
    }
    pen.fillStyle = GREEN;
    pen.textAlign = 'left';
    pen.font = `600 38px ${mono}`;
    pen.fillText(label, 4, STRIP + (CELL - STRIP) / 2, CELL - 8);
};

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
        gl.generateMipmap(gl.TEXTURE_2D);
        return cell;
    };

    return {
        codeOf: sheet => {
            const key = `${sheet.name} ${sheet.label}`;
            const cell = cells.get(key) ?? print(sheet);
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

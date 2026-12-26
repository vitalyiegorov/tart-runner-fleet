import { MARK_BAR, MARK_U } from '@/lib/brand';
import { tune } from '@/stage/gl/texture';
import { family } from '@/stage/labels';
import { GIB_PER_UNIT, HOST } from '@/stage/shapes';

const MAT = 2048;
/** The mat drawing covers 15 units: the whole top of the machine. */
const UNIT = MAT / 15;
const EDGE = HOST.cpu / 2;
const RULER = { near: 6.14, far: 6.86 };

const RED = '#f00';
const GREEN = '#0f0';
const BLUE = '#00f';

const paper = (width: number, height: number): CanvasRenderingContext2D => {
    const canvas = document.createElement('canvas');
    canvas.width = width;
    canvas.height = height;
    const pen = canvas.getContext('2d');
    if (pen === null) {
        throw new Error('No 2D canvas for the printed mat');
    }
    pen.fillStyle = '#000';
    pen.fillRect(0, 0, width, height);
    pen.globalCompositeOperation = 'lighter';
    return pen;
};

const place = (value: number): number => (value + 7.5) * UNIT;

const rule = (pen: CanvasRenderingContext2D, from: readonly [number, number], to: readonly [number, number]) => {
    pen.beginPath();
    pen.moveTo(...from);
    pen.lineTo(...to);
    pen.stroke();
};

const drawGrid = (pen: CanvasRenderingContext2D) => {
    for (let line = -EDGE; line <= EDGE; line += 0.5) {
        const isWhole = Number.isInteger(line);
        const isMain = isWhole && (line + EDGE) % 4 === 0;
        pen.lineWidth = isMain ? 5 : 2.4;
        const minor = isWhole ? 0.46 : 0.2;
        pen.globalAlpha = isMain ? 0.85 : minor;
        rule(pen, [place(line), place(-EDGE)], [place(line), place(EDGE)]);
        rule(pen, [place(-EDGE), place(line)], [place(EDGE), place(line)]);
    }
    pen.globalAlpha = 1;
};

const drawRulers = (pen: CanvasRenderingContext2D, mono: string) => {
    const depth = (RULER.far - RULER.near) * UNIT;
    pen.fillStyle = GREEN;
    pen.fillRect(place(-EDGE), place(RULER.near), 2 * EDGE * UNIT, depth);
    pen.fillStyle = BLUE;
    pen.fillRect(place(RULER.near), place(-EDGE), depth, 2 * EDGE * UNIT);
    pen.fillStyle = RED;
    pen.textAlign = 'center';
    pen.textBaseline = 'middle';
    pen.font = `600 54px ${mono}`;
    const middle = place((RULER.near + RULER.far) / 2) + 3;
    for (let step = 1; step <= HOST.cpu; step += 1) {
        pen.fillText(String(step), place(step - EDGE - 0.5), middle);
        pen.save();
        pen.translate(middle, place(EDGE - step + 0.5));
        pen.rotate(-Math.PI / 2);
        pen.fillText(String(step * GIB_PER_UNIT), 0, 0);
        pen.restore();
    }
};

/** Red: chalk. Green and blue: the CPU and memory rulers, lit by the shader where a job stands. The logo is green too: it never dims. */
const printMat = (): HTMLCanvasElement => {
    const pen = paper(MAT, MAT);
    const mono = family('--font-geist-mono');
    pen.strokeStyle = RED;
    drawGrid(pen);
    drawRulers(pen, mono);
    pen.fillStyle = RED;
    pen.font = `600 40px ${mono}`;
    pen.textAlign = 'right';
    pen.fillText('CPU', place(-EDGE) - 14, place(6.5) + 3);
    pen.save();
    pen.translate(place(6.5) + 3, place(-EDGE) - 14);
    pen.rotate(-Math.PI / 2);
    pen.textAlign = 'left';
    pen.fillText('GiB', 0, 0);
    pen.restore();
    pen.save();
    /* Turned to face the reader, who looks across the corner of the machine. */
    pen.translate(place(4), place(4));
    pen.rotate(-Math.PI / 4);
    pen.scale((2.3 * UNIT) / 48, (2.3 * UNIT) / 48);
    pen.translate(-32, -32);
    const mark = new Path2D(`${MARK_U} ${MARK_BAR}`);
    pen.fillStyle = '#ff0';
    pen.clip(mark);
    pen.fillRect(0, 0, 64, 64);
    pen.restore();
    return pen.canvas;
};

export const createMatTexture = (gl: WebGL2RenderingContext): WebGLTexture => {
    const texture = gl.createTexture();
    gl.bindTexture(gl.TEXTURE_2D, texture);
    gl.texImage2D(gl.TEXTURE_2D, 0, gl.RGBA, gl.RGBA, gl.UNSIGNED_BYTE, printMat());
    gl.generateMipmap(gl.TEXTURE_2D);
    return tune(gl, texture);
};

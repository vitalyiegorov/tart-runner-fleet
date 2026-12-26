import { MARK_BAR, MARK_U } from '@/components/brand';
import { HOST, SHAPE_LIST } from '@/stage/shapes';

const CELL = 512;
const COLUMNS = 4;
const ROWS = 2;
const STRIP = 0.857 * CELL;
const MAT = 2048;
/** The mat drawing covers 15 units: the whole top of the machine. */
const UNIT = MAT / 15;
const EDGE = 6;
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
        throw new Error('No 2D canvas for the printed labels');
    }
    pen.fillStyle = '#000';
    pen.fillRect(0, 0, width, height);
    pen.globalCompositeOperation = 'lighter';
    return pen;
};

const family = (name: string): string => getComputedStyle(document.body).getPropertyValue(name).trim();

/** One cell per shape: the large name and register marks in red, the runner label strip in green. */
export const printLabels = (): HTMLCanvasElement => {
    const pen = paper(CELL * COLUMNS, CELL * ROWS);
    const display = family('--font-display');
    const mono = family('--font-geist-mono');
    SHAPE_LIST.forEach((shape, index) => {
        const x = (index % COLUMNS) * CELL;
        const y = Math.floor(index / COLUMNS) * CELL;
        pen.fillStyle = RED;
        pen.strokeStyle = RED;
        pen.textAlign = 'center';
        pen.textBaseline = 'middle';
        pen.font = `800 ${shape.name.length > 3 ? 178 : 220}px ${display}`;
        pen.fillText(shape.name, x + CELL / 2, y + 236);
        pen.font = `500 27px ${mono}`;
        pen.fillText(shape.label, x + CELL / 2, y + 366);
        pen.lineWidth = 5;
        for (const [cornerX, cornerY] of [
            [58, 58],
            [454, 58],
            [58, 454],
            [454, 454]
        ] as const) {
            pen.beginPath();
            pen.moveTo(x + cornerX - 18, y + cornerY);
            pen.lineTo(x + cornerX + 18, y + cornerY);
            pen.moveTo(x + cornerX, y + cornerY - 18);
            pen.lineTo(x + cornerX, y + cornerY + 18);
            pen.stroke();
        }
        pen.fillStyle = GREEN;
        pen.textAlign = 'left';
        pen.font = `600 38px ${mono}`;
        pen.fillText(shape.label, x + 4, y + STRIP + (CELL - STRIP) / 2, CELL - 8);
    });
    return pen.canvas;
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
        pen.globalAlpha = isMain ? 0.85 : 0.2;
        if (isWhole) {
            pen.globalAlpha = isMain ? 0.85 : 0.46;
        }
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
        pen.fillText(String(step * 2), 0, 0);
        pen.restore();
    }
};

/** Red: chalk. Green and blue: the CPU and memory rulers, lit by the shader where a job stands. */
export const printMat = (): HTMLCanvasElement => {
    const pen = paper(MAT, MAT);
    const mono = family('--font-geist-mono');
    pen.strokeStyle = RED;
    drawGrid(pen);
    drawRulers(pen, mono);
    pen.fillStyle = RED;
    pen.font = `600 40px ${mono}`;
    pen.textAlign = 'left';
    pen.fillText(`CPU ${HOST.cpu}`, place(-EDGE), place(-6.5));
    pen.save();
    pen.translate(place(-6.5), place(EDGE));
    pen.rotate(-Math.PI / 2);
    pen.fillText(`MEMORY ${HOST.memory} GiB`, 0, 0);
    pen.restore();
    pen.save();
    /* Turned to face the reader, who looks across the corner of the machine. */
    pen.translate(place(4), place(4));
    pen.rotate(-Math.PI / 4);
    pen.scale((2.3 * UNIT) / 48, (2.3 * UNIT) / 48);
    pen.translate(-32, -32);
    const mark = new Path2D(`${MARK_U} ${MARK_BAR}`);
    pen.clip(mark);
    pen.fillRect(0, 0, 64, 64);
    pen.restore();
    return pen.canvas;
};

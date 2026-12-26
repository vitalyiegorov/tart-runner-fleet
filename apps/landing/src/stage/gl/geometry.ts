import type { Geometry } from './mesh';

const grid = (indices: number[], first: number, [columns, rows]: readonly [number, number]) => {
    for (let row = 0; row < rows; row += 1) {
        for (let column = 0; column < columns; column += 1) {
            const at = first + row * (columns + 1) + column;
            indices.push(at, at + 1, at + columns + 1, at + 1, at + columns + 2, at + columns + 1);
        }
    }
};

const FACE_CELLS = 6;

/**
 * Six panels of card, flat. The vertex shader folds them; each vertex carries
 * its panel, its place on the panel, and which side of the card it is on.
 */
export const paperGeometry = (): Geometry => {
    const vertices: number[] = [];
    const indices: number[] = [];
    for (let face = 0; face < 6; face += 1) {
        for (const side of [1, -1]) {
            const first = vertices.length / 10;
            for (let row = 0; row <= FACE_CELLS; row += 1) {
                for (let column = 0; column <= FACE_CELLS; column += 1) {
                    vertices.push(column / FACE_CELLS, row / FACE_CELLS, side, 0, side, 0, face, 0, 0, 0);
                }
            }
            grid(indices, first, [FACE_CELLS, FACE_CELLS]);
        }
    }
    return { vertices: new Float32Array(vertices), indices: new Uint16Array(indices) };
};

export interface SlabSize {
    readonly half: readonly [number, number];
    readonly radius: number;
    readonly height: number;
    readonly bevel: number;
}

const CORNER_STEPS = 14;
const BEVEL_STEPS = 5;

const outline = ({ half, radius }: SlabSize): (readonly [number, number, number, number])[] => {
    const points: (readonly [number, number, number, number])[] = [];
    for (let corner = 0; corner < 4; corner += 1) {
        const signX = corner === 0 || corner === 3 ? 1 : -1;
        const signZ = corner < 2 ? 1 : -1;
        for (let step = 0; step <= CORNER_STEPS; step += 1) {
            const angle = ((corner + step / CORNER_STEPS) * Math.PI) / 2;
            points.push([signX * (half[0] - radius), signZ * (half[1] - radius), Math.cos(angle), Math.sin(angle)]);
        }
    }
    return points;
};

/** A rounded slab, its top at y = 0, with softly turned edges above and below. */
export const slabGeometry = (size: SlabSize): Geometry => {
    const { height, bevel, radius } = size;
    const rings: (readonly [number, number, number])[] = [];
    for (let step = 0; step <= BEVEL_STEPS; step += 1) {
        const angle = ((step / BEVEL_STEPS) * Math.PI) / 2;
        rings.push([bevel * (1 - Math.sin(angle)), -bevel * (1 - Math.cos(angle)), angle]);
    }
    const lower = rings.toReversed().map(([inset, y, angle]) => [inset, -height - y, Math.PI - angle] as const);
    const profile = [...rings, ...lower];
    const points = outline(size);
    const vertices: number[] = [];
    const indices: number[] = [];
    for (const [inset, y, angle] of profile) {
        for (const [x, z, nx, nz] of [...points, ...points.slice(0, 1)]) {
            const reach = radius - inset;
            vertices.push(x + nx * reach, y, z + nz * reach, nx * Math.sin(angle), Math.cos(angle), nz * Math.sin(angle), 0, 0, 0, 0);
        }
    }
    grid(indices, 0, [points.length, profile.length - 1]);
    const center = vertices.length / 10;
    vertices.push(0, 0, 0, 0, 1, 0, 0, 0, 0, 0);
    for (let index = 0; index < points.length; index += 1) {
        indices.push(center, index, index + 1);
    }
    return { vertices: new Float32Array(vertices), indices: new Uint16Array(indices) };
};

export const floorGeometry = (reach: number): Geometry => ({
    vertices: new Float32Array(
        [
            [-1, -1],
            [1, -1],
            [-1, 1],
            [1, 1]
        ].flatMap(([x = 0, z = 0]) => [x * reach, 0, z * reach, 0, 1, 0, 0, 0, 0, 0])
    ),
    indices: new Uint16Array([0, 1, 2, 1, 3, 2])
});

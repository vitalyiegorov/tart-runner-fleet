export type Vec3 = readonly [number, number, number];

const subtract = (a: Vec3, b: Vec3): Vec3 => [a[0] - b[0], a[1] - b[1], a[2] - b[2]];
const dot = (a: Vec3, b: Vec3): number => a[0] * b[0] + a[1] * b[1] + a[2] * b[2];
const cross = (a: Vec3, b: Vec3): Vec3 => [a[1] * b[2] - a[2] * b[1], a[2] * b[0] - a[0] * b[2], a[0] * b[1] - a[1] * b[0]];
export const normalize = (v: Vec3): Vec3 => {
    const length = Math.hypot(...v);
    return [v[0] / length, v[1] / length, v[2] / length];
};

/** Column-major product, as WebGL reads it. */
export const multiply = (a: Float32Array, b: Float32Array): Float32Array => {
    const out = new Float32Array(16);
    for (let column = 0; column < 4; column += 1) {
        for (let row = 0; row < 4; row += 1) {
            let sum = 0;
            for (let k = 0; k < 4; k += 1) {
                sum += (a[k * 4 + row] ?? 0) * (b[column * 4 + k] ?? 0);
            }
            out[column * 4 + row] = sum;
        }
    }
    return out;
};

export const lookAt = (eye: Vec3, target: Vec3): Float32Array => {
    const z = normalize(subtract(eye, target));
    const x = normalize(cross([0, 1, 0], z));
    const y = cross(z, x);
    return new Float32Array([x[0], y[0], z[0], 0, x[1], y[1], z[1], 0, x[2], y[2], z[2], 0, -dot(x, eye), -dot(y, eye), -dot(z, eye), 1]);
};

export const orthographic = (half: number, near: number, far: number): Float32Array =>
    new Float32Array([1 / half, 0, 0, 0, 0, 1 / half, 0, 0, 0, 0, -2 / (far - near), 0, 0, 0, -(far + near) / (far - near), 1]);

export interface Lens {
    readonly half: number;
    readonly aspect: number;
    /** Moves the vanishing point, so the subject sits in the free half of the page without distortion. */
    readonly shiftX: number;
    readonly shiftY: number;
    readonly near: number;
    readonly far: number;
}

export const perspective = ({ half, aspect, shiftX, shiftY, near, far }: Lens): Float32Array =>
    new Float32Array([
        1 / (half * aspect),
        0,
        0,
        0,
        0,
        1 / half,
        0,
        0,
        -shiftX,
        -shiftY,
        -(far + near) / (far - near),
        -1,
        0,
        0,
        (-2 * far * near) / (far - near),
        0
    ]);

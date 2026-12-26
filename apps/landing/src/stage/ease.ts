import type { Vec3 } from './gl/matrix';

export const clamp = (value: number): number => Math.min(1, Math.max(0, value));

export const mix = (from: number, to: number, amount: number): number => from + (to - from) * amount;

/** The same for a point or a colour. */
export const mixAll = (from: Vec3, to: Vec3, amount: number): Vec3 => [
    mix(from[0], to[0], amount),
    mix(from[1], to[1], amount),
    mix(from[2], to[2], amount)
];

/** Progress of `value` from `from` to `to`, eased at both ends. */
export const ramp = (value: number, from: number, to: number): number => {
    const t = clamp((value - from) / (to - from));
    return t * t * t * (t * (t * 6 - 15) + 10);
};

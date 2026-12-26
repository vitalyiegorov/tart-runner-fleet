export const clamp = (value: number, low = 0, high = 1): number => Math.min(high, Math.max(low, value));

export const mix = (from: number, to: number, amount: number): number => from + (to - from) * amount;

/** Progress of `value` from `from` to `to`, eased at both ends. */
export const ramp = (value: number, from: number, to: number): number => {
    const t = clamp((value - from) / (to - from));
    return t * t * t * (t * (t * 6 - 15) + 10);
};

const SLOW_FRAME = 0.024;
/** Frames looked at together. Their median is not moved by a late one, or by a while out of sight. */
const FRAMES = 31;
/** Well over twice as few pixels: enough to win a whole screen refresh, or the pixels were not what took the time. */
const STEP = 0.64;
/** How much faster frames have to get for a coarser picture to have been worth it. */
const GAIN = 0.95;

/**
 * Makes the picture coarser while the machine cannot keep up, but only for as long as that helps. A phone in
 * Low Power Mode gives every page 30 frames a second, however little there is to draw. Returns the pixels to
 * draw for each one on the page, given how long the last frame took.
 */
export const createSharpness = (finest: number, coarsest: number) => {
    let ratio = finest;
    let finer = finest;
    let before = Infinity;
    let isWorthIt = true;
    let frames: number[] = [];
    return (delta: number): number => {
        if (!isWorthIt || frames.push(delta) < FRAMES) {
            return ratio;
        }
        const pace = frames.toSorted((a, b) => a - b)[(FRAMES - 1) / 2] ?? 0;
        frames = [];
        if (pace <= SLOW_FRAME) {
            before = Infinity;
            return ratio;
        }
        /* A step that did not help is taken back, and no other is tried. */
        isWorthIt = pace < before * GAIN;
        [finer, ratio] = isWorthIt ? [ratio, Math.max(coarsest, ratio * STEP)] : [finer, finer];
        before = pace;
        return ratio;
    };
};

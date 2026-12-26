const SLOW_FRAME = 0.024;
const SLOW_LIMIT = 30;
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
    let slow = 0;
    let spent = 0;
    let frames = 0;
    let before = Infinity;
    let isWorthIt = true;
    const startOver = () => {
        slow = 0;
        spent = 0;
        frames = 0;
    };
    return (delta: number): number => {
        slow += delta > SLOW_FRAME ? 1 : -1;
        spent += delta;
        frames += 1;
        if (slow < 0) {
            startOver();
        }
        if (isWorthIt && slow > SLOW_LIMIT) {
            const pace = spent / frames;
            /* A step that did not help is taken back, and no other is tried. */
            isWorthIt = pace < before * GAIN;
            [finer, ratio] = isWorthIt ? [ratio, Math.max(coarsest, ratio * STEP)] : [finer, finer];
            before = pace;
            startOver();
        }
        return ratio;
    };
};

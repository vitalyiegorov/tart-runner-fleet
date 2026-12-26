const SLOW_FRAME = 0.024;
const SLOW_LIMIT = 30;
const STEP = 0.8;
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
    let pace = 0;
    let before = Infinity;
    let isWorthIt = true;
    return (delta: number): number => {
        pace += (delta - pace) * 0.1;
        slow = delta > SLOW_FRAME ? slow + 1 : Math.max(0, slow - 1);
        if (isWorthIt && slow > SLOW_LIMIT && ratio > coarsest) {
            /* A step that did not help is taken back, and no other is tried. */
            isWorthIt = pace < before * GAIN;
            [finer, ratio] = isWorthIt ? [ratio, Math.max(coarsest, ratio * STEP)] : [finer, finer];
            before = pace;
            slow = 0;
        }
        return ratio;
    };
};

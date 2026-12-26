import { expect, test } from '@playwright/test';

import { createSharpness } from '../../src/stage/sharpness';

/** The pixels drawn for each one on the page after ten seconds on a machine that takes `frameFor` them. */
const settle = (frameFor: (ratio: number) => number) => {
    const sharpness = createSharpness(2, 1);
    let ratio = 2;
    for (let passed = 0; passed < 10; passed += frameFor(ratio)) {
        ratio = sharpness(frameFor(ratio));
    }
    return ratio;
};

test.describe('the picture is only as coarse as it has to be', () => {
    test('a page that is given 30 frames a second, however little it draws, stays sharp', () => {
        expect(settle(() => 1 / 30)).toBe(2);
    });

    test('a machine that cannot keep up gets a picture it can draw in time', () => {
        /* Seconds for the finest picture. A frame is shown at the next refresh of the screen. */
        const late = [0.026, 0.03, 0.033, 0.045].filter(work => {
            const frameFor = (pixels: number) => Math.ceil(work * (pixels / 2) ** 2 * 60) / 60;
            return frameFor(settle(frameFor)) > 1 / 60;
        });
        expect(late).toEqual([]);
        expect(settle(() => 1 / 60)).toBe(2);
    });
});

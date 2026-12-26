import { expect, test } from '@playwright/test';

import { createSharpness } from '../../src/stage/sharpness';

/** Seconds from one frame to the next, for a picture of so many pixels, so long after the start. */
type Machine = (ratio: number, passed: number) => number;

/** The pixels drawn for each one on the page after twenty seconds. */
const settle = (machine: Machine) => {
    const sharpness = createSharpness(2, 1);
    let ratio = 2;
    let frame = 0;
    for (let passed = 0; passed < 20; passed += frame) {
        frame = machine(ratio, passed);
        ratio = sharpness(frame);
    }
    return ratio;
};

/** A machine that needs this long for the finest picture. A frame is shown at the next refresh of the screen. */
const slowMachine =
    (work: number): Machine =>
    ratio =>
        Math.ceil(work * (ratio / 2) ** 2 * 60) / 60;

test.describe('the picture is only as coarse as it has to be', () => {
    test('a page that is given 30 frames a second, however little it draws, stays sharp', () => {
        expect(settle(() => 1 / 30)).toBe(2);
    });

    test('one late frame, or a while in the background, does not pass for a slow machine', () => {
        for (const gap of [0.1, 0.24, 5]) {
            expect(settle((_, passed) => (passed === 0 ? gap : 1 / 30))).toBe(2);
            expect(settle((_, passed) => (passed === 0 ? gap : 1 / 60))).toBe(2);
        }
    });

    test('a machine that cannot keep up gets a picture it can draw in time', () => {
        for (const work of [0.026, 0.03, 0.033, 0.045]) {
            const machine = slowMachine(work);
            expect(machine(settle(machine), 0)).toBe(1 / 60);
        }
        expect(settle(() => 1 / 60)).toBe(2);
    });

    test('a slow moment later on does not take back what helped', () => {
        const machine = slowMachine(0.03);
        const ratio = settle((pixels, passed) => (passed > 8 && passed < 10 ? 1 / 30 : machine(pixels, passed)));
        expect(machine(ratio, 0)).toBe(1 / 60);
    });
});

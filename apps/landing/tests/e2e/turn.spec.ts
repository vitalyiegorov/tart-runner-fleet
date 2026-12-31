import { expect, test } from '@playwright/test';

import { compose } from '../../src/stage/compose';
import { OPEN } from '../../src/stage/measure';
import { SHAPES } from '../../src/stage/shapes';
import { CHANGES } from '../../src/stage/words';

/** The picture at one place of the story. */
const at = (progress: number) =>
    compose({
        progress,
        seconds: 0,
        loop: 0,
        night: 1,
        pointer: [0, 0],
        aspect: 1.6,
        measure: { stops: [], rooms: Array.from({ length: 7 }, () => OPEN), isTall: false },
        queue: { jobs: [], now: 0 },
        canStart: true,
        queueFresh: 1,
        own: SHAPES.giant
    });

/** The words that can be read on the mat: "waits", "free", "cores in use" or "fits". */
const signsAt = (progress: number): readonly string[] =>
    at(progress)
        .marks.filter(({ tone, ink, sheet }) => sheet !== null && tone[3] * ink > 0.01)
        .map(({ sheet }) => sheet?.label ?? '');

/** The box or paper of the big job. The mat is 12 wide; what stands further out is on the second machine. */
const giantAt = (progress: number) => at(progress).poses.find(({ sheet, x }) => sheet.name === SHAPES.giant.name && x < 6);

/** From the burning of the small boxes to the scene of the big one, in thousandths. */
const PLACES = Array.from({ length: 1001 }, (_, index) => 3 + index / 1000);

/** Whether no box stands on the mat. One is gone from sight a little before its fire is out. */
const isEmpty = (progress: number): boolean => at(progress).poses.every(({ burn, y }) => burn > 0.62 || y > 0);

test.describe('the turn of the big job', () => {
    test('nothing on the mat says that it waits once the boxes in its way have burned', () => {
        const late = PLACES.filter(place => isEmpty(place) && signsAt(place).some(label => label !== 'fits'));
        expect(late).toEqual([]);
    });

    test('it fits before its paper is called, and nothing is written under the paper', () => {
        const fitting = PLACES.filter(place => signsAt(place).includes('fits'));
        expect(fitting.length).toBeGreaterThan(100);
        const called = PLACES.find(place => (giantAt(place)?.takes[0] ?? 0) > 0) ?? 0;
        expect(called).toBeGreaterThan(Math.max(...fitting));
    });

    test('it has finished when the words say so, and before the host goes quiet', () => {
        const dark = PLACES.findLast(place => (giantAt(place)?.glow ?? 0) > 0.05) ?? 0;
        /* The words come in within a fifth of a second, in which the picture goes about a tenth of the way. */
        expect(dark).toBeLessThan((CHANGES[3]?.[0].come ?? 0) + 0.17);
        const quiet = PLACES.find(place => at(place).fresh < 0.95) ?? 0;
        expect(quiet).toBeGreaterThan(dark);
        expect(at(4).fresh).toBe(0);
    });
});

test('the machine is seen clean with the words that promise it', () => {
    const clean = Array.from({ length: 400 }, (_, index) => 2 + index / 1000).find(place => (giantAt(place)?.burn ?? 1) > 0.65) ?? 3;
    expect((CHANGES[2]?.[0].leave ?? 0) - clean).toBeGreaterThan(0.05);
});

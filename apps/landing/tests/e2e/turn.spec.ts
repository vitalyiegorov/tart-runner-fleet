import { expect, test } from '@playwright/test';

import { compose } from '../../src/stage/compose';
import { NEVER } from '../../src/stage/job';
import { OPEN } from '../../src/stage/measure';
import { restAt } from '../../src/stage/pace';
import { SHAPES } from '../../src/stage/shapes';
import { CHANGES, wordsAt } from '../../src/stage/words';

import type { Frame } from '../../src/stage/frame';
import type { Pose } from '../../src/stage/job';

/** The picture at one place of the story. */
const at = (progress: number, own = SHAPES.giant) =>
    compose({
        progress,
        seconds: 0,
        loop: 0,
        night: 1,
        pointer: [0, 0],
        aspect: 1.6,
        measure: { stops: [], rooms: Array.from({ length: 7 }, () => OPEN), isTall: false },
        queue: { jobs: [{ shape: SHAPES.medium, queued: 0, landed: 5, ended: NEVER, deleted: NEVER }], now: 50 },
        canStart: true,
        queueFresh: 1,
        own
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

const isGiantLit = (progress: number): boolean => (giantAt(progress)?.glow ?? 0) > 0.05;

/** Whether the light of the host has started to go out. */
const isHostQuiet = (progress: number): boolean => at(progress).fresh < 0.95;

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
        const dark = PLACES.findLast(place => isGiantLit(place)) ?? 0;
        const quiet = PLACES.find(place => isHostQuiet(place)) ?? 0;
        expect(quiet).toBeGreaterThan(dark);
        expect(at(4).fresh).toBe(0);

        /* The words come in within a fifth of a second, in which the picture goes about this far. */
        expect(dark).toBeLessThan((CHANGES[3]?.[0].come ?? 0) + 0.08);
        /* Who stops there reads about what is seen. */
        const signal = PLACES.filter(place => wordsAt(restAt(place, 1)).scene === 4);
        expect(signal.length).toBeGreaterThan(100);
        expect(signal.filter(place => isGiantLit(place) || !isHostQuiet(place))).toEqual([]);
    });
});

test('the machine is seen clean with the words that promise it', () => {
    const clean = Array.from({ length: 400 }, (_, index) => 2 + index / 1000).find(place => (giantAt(place)?.burn ?? 1) > 0.65) ?? 3;
    expect((CHANGES[2]?.[0].leave ?? 0) - clean).toBeGreaterThan(0.05);
});

type Sight = (frame: Frame) => boolean;

/** The big box or its paper, the only one of its size. */
const giant =
    (holds: (pose: Pose) => boolean): Sight =>
    ({ poses }) =>
        poses.some(pose => pose.sheet.name === SHAPES.giant.name && holds(pose));

/** The box or paper of any other job. */
const other =
    (holds: (pose: Pose) => boolean): Sight =>
    ({ poses }) =>
        poses.some(pose => pose.sheet.name !== SHAPES.giant.name && holds(pose));

const isGiantStanding = giant(({ fold, y }) => fold === 1 && y < 0.5);
const isMachineFree: Sight = ({ poses }) => poses.every(({ sheet, y }) => sheet.name === SHAPES.giant.name || y > 0.2);
const isDrawerIn: Sight = ({ drawer }) => drawer < 0.5;
const isSecondNear: Sight = ({ machines }) => (machines[1]?.origin[0] ?? Infinity) < 30;
const isCameraLow: Sight = ({ view }) => view.eye[1] < (at(1).view.eye[1] + at(2).view.eye[1]) / 2;

/** On one way: what shows that the old scene has come apart, and the first thing that belongs to the new one. */
const SIGHTS: readonly (readonly [string, Sight, Sight])[] = [
    ['the opening boxes rise, and the paper of the label comes', other(({ y }) => y > 2), giant(({ width }) => width > 0.5)],
    ['the box rises, and its open paper makes room for the opening boxes', giant(({ y }) => y > 2), giant(({ y }) => y > 2.6)],
    ['the light goes out, and the camera has come down to the box', giant(({ glow }) => glow < 0.5), isCameraLow],
    ['the burned box is whole again, and lit', giant(({ glow }) => glow > 0.8), giant(({ glow }) => glow > 0.8)],
    ['the first small sheet comes over the clean machine', other(({ width }) => width > 0.3), other(({ width }) => width > 0.3)],
    ['one box rises, and at last none of them stands on the machine', other(({ y }) => y > 0.2), isMachineFree],
    ['the big box stands folded on the machine', isGiantStanding, isGiantStanding],
    ['the host reports again, and the big box is lit', ({ fresh }) => fresh > 0.5, giant(({ glow }) => glow > 0.5)],
    ['the big box burns, and the second machine comes', giant(({ burn }) => burn > 0.4), isSecondNear],
    ['the drawer goes in, and the big box is there again', isDrawerIn, giant(({ burn }) => burn < 0.9)],
    [
        'the drawer goes in, and the queue says what fits',
        isDrawerIn,
        ({ marks }) => marks.some(({ sheet, ink }) => sheet !== null && ink > 0)
    ],
    ['the box of the queue rises, and the second machine comes', other(({ y }) => y > 2), isSecondNear]
];

/** This near to each other, in parts of the way, words and thing are one event. */
const NEAR = 0.1;

test.describe('the words change with the picture', () => {
    for (const [row, [name, isApart, isThere]] of SIGHTS.entries()) {
        const scene = Math.floor(row / 2);
        const way = row % 2 === 0 ? 1 : -1;
        const from = way > 0 ? scene : scene + 1;
        test(`from scene ${from} to ${from + way}: ${name}`, () => {
            const { leave, come } = CHANGES[scene]?.[row % 2] ?? { leave: NaN, come: NaN };
            const parts = Array.from({ length: 201 }, (_, index) => index / 200);
            const find = (holds: Sight) => parts.find(part => holds(at(from + way * part))) ?? NaN;
            expect((leave - from) * way).toBeLessThanOrEqual(find(isApart));
            expect(Math.abs((come - from) * way - find(isThere))).toBeLessThan(NEAR);
        });
    }
});

/** The boxes, papers and marks, for a reader who has set this size. */
const boxesAt = (place: number, own: typeof SHAPES.giant): string => {
    const { poses, marks } = at(place, own);
    return JSON.stringify([poses, marks]);
};

test.describe('a reader who stops on the way', () => {
    const everywhere = Array.from({ length: 601 }, (_, index) => index / 100);
    const wordsOn = (way: number) => everywhere.map(place => wordsAt(restAt(place, way)));

    test('reads the same words, whichever way they came', () => {
        expect(wordsOn(1).every(({ isShown }) => isShown)).toBe(true);
        expect(wordsOn(1)).toEqual(wordsOn(-1));
    });

    test('sees what the controls next to the picture change', () => {
        const withControls = everywhere.filter(place => [1, 6].includes(wordsAt(restAt(place)).scene));
        expect(withControls.length).toBeGreaterThan(100);
        expect(withControls.filter(place => boxesAt(place, SHAPES.giant) === boxesAt(place, SHAPES.small))).toEqual([]);
    });

    test('has the opening words with the opening boxes, until the paper of the label is there', () => {
        const opening = everywhere.filter(place => wordsAt(restAt(place)).scene === 0);
        const isPaperOpen = giant(({ width }) => width > 6);
        expect(opening.filter(place => isPaperOpen(at(place)))).toEqual([]);
    });
});

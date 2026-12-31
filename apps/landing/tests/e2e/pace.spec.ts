import { expect, test } from '@playwright/test';

import { followPage, restAt } from '../../src/stage/pace';
import { CHANGES, TURNS, followWords, wordsAt } from '../../src/stage/words';

import type { Travel } from '../../src/stage/pace';
import type { Words } from '../../src/stage/words';

const clamp = (value: number): number => Math.min(1, Math.max(0, value));

/** The reader's place after so many seconds. */
type Page = (passed: number) => number;

/** One swipe as Safari ends it: a whole scene in eight tenths of a second, fast at first. */
const swipe = (passed: number): number => 1 - (1 - Math.min(1, Math.max(0, passed / 0.8))) ** 2;

const follow = (page: Page, rate: number, seconds = 6): readonly Travel[] => {
    let at = restAt(page(0));
    return Array.from({ length: seconds * rate }, (_, frame) => {
        at = followPage(at, page((frame + 1) / rate), 1 / rate);
        return at;
    });
};

const readAll = (way: readonly Travel[]): readonly Words[] => {
    let words = wordsAt(restAt(Math.round(way[0]?.goal ?? 0)));
    return way.map(travel => {
        words = followWords(words, travel);
        return words;
    });
};

const readAlong = (page: Page, rate: number, seconds = 6): readonly Words[] => readAll(follow(page, rate, seconds));

/** Whose words were shown, one after the other, and the longest time without any, in seconds. */
const read = (page: Page, rate: number, seconds = 6) => {
    const words = readAlong(page, rate, seconds);
    const shown = words.filter(({ isShown }) => isShown).map(({ scene }) => scene);
    let none = 0;
    const waits = words.map(({ isShown }) => {
        none = isShown ? 0 : none + 1;
        return none;
    });
    return { order: shown.filter((scene, index) => scene !== shown[index - 1]), empty: Math.max(...waits) / rate };
};

/** From the first change that can be seen to the last one, in seconds. */
const lasts = (way: readonly Travel[], rate: number): number => {
    const [from, to] = [way[0]?.progress ?? 0, way.at(-1)?.progress ?? 0];
    const last = way.findLastIndex(({ progress }) => Math.abs(progress - to) > 0.01);
    return (last - way.findIndex(({ progress }) => Math.abs(progress - from) > 0.01)) / rate;
};

/** Where the words of a scene leave on this way, or where the next ones come. */
const placeOf = (scene: number, what: 'leave' | 'come', way: number): number => {
    const change = way > 0 ? CHANGES[scene]?.[0] : CHANGES[scene - 1]?.[1];
    return change?.[what] ?? way * Infinity;
};

/** Whether the reader has gone on past the place up to which a picture that rests shows this scene. */
const isBeyond = ({ goal, way }: Travel, scene: number): boolean =>
    (goal - (TURNS[way > 0 ? scene : scene - 1] ?? way * Infinity)) * way > 0;

/** Words that are still there although the reader and the picture goes on from their scene. */
const isLate = (at: Travel, { scene, isShown }: Words): boolean =>
    isShown && isBeyond(at, scene) && at.speed * at.way > 0 && (at.progress - placeOf(scene, 'leave', at.way)) * at.way > 0;

/** No words, although the picture stands between the two places of the scene its reader is in, or is going to. */
const isMissing = (at: Travel, { isShown }: Words): boolean => {
    const { progress, way } = at;
    const scene = CHANGES.filter(([on, back]) => progress > (way > 0 ? on : back).come).length;
    const isThere = (progress - placeOf(scene, 'leave', way)) * way <= 0;
    return !isShown && isThere && !isBeyond(at, scene);
};

/** The most frames in a row for which something holds. */
const longest = (frames: readonly boolean[]): number => {
    let count = 0;
    return Math.max(
        ...frames.map(holds => {
            count = holds ? count + 1 : 0;
            return count;
        })
    );
};

/** Four drags through a scene, and the page pulled back a little each time the fingers let go for a moment. */
const drags =
    (apart: number): Page =>
    passed => {
        const last = 2.2 + 3 * apart;
        const pulls = [0, 1, 2].map(index => clamp((passed - 0.55 - index * (0.55 + apart)) / apart) * apart);
        const moves = [0, 1, 2, 3].map(index => Math.min(0.55, Math.max(0, passed - index * (0.55 + apart))));
        const place = moves.reduce((all, part) => all + part * 0.78, 0) - pulls.reduce((all, part) => all + part * 1.1, 0);
        return passed < last ? place : 1 + (place - 1) * Math.exp((last - passed) / 0.12);
    };

const swipes = (count: number, passed: number, apart: number): number =>
    Array.from({ length: count }, (_, index) => swipe(passed - index * apart)).reduce((all, part) => all + part);

const roundTrip = (passed: number, apart: number): number => swipe(Math.min(passed, apart)) * (1 - swipe(passed - apart));

const KINDS: readonly (readonly [string, (passed: number, apart: number) => number])[] = [
    ['two on', (passed, apart) => swipes(2, passed, apart)],
    ['three on', (passed, apart) => swipes(3, passed, apart)],
    ['two back', (passed, apart) => -swipes(2, passed, apart)],
    ['three back', (passed, apart) => -swipes(3, passed, apart)],
    ['on and round', roundTrip],
    ['back and round', (passed, apart) => -roundTrip(passed, apart)]
];

/** Swipes 0.2 to 1.5 seconds apart, from each scene, and some drags. */
const JOURNEYS: readonly (readonly [string, Page])[] = [
    ...Array.from({ length: 14 }, (_, index) => 0.2 + index / 10).flatMap(apart =>
        [0, 1, 2, 3, 4, 5, 6].flatMap(scene =>
            KINDS.map(([name, move]): readonly [string, Page] => [
                `${name}, ${apart.toFixed(1)} s apart, from ${scene}`,
                passed => Math.min(6, Math.max(0, scene + move(passed, apart)))
            ])
        )
    ),
    ...[0.04, 0.06, 0.08, 0.1].map((apart): readonly [string, Page] => [`drags, ${apart} s apart`, drags(apart)])
];

/** As Safari on a Mac logged it: the page lets go for a moment, and the next drag takes it on. */
const pulledBack: Page = passed => {
    const pull = Math.min(0.07, Math.max(0, passed - 0.5)) * 1.6;
    return Math.min(1, Math.min(passed, 0.5) * 0.78 - pull + Math.max(0, passed - 0.57) * 0.78);
};

const toSignal: Page = passed => 3 + swipe(passed);

/** A swipe, and before it has run out another one back. */
const change = (passed: number): number => (passed < 0.6 ? swipe(passed) : swipe(0.6) * (1 - swipe(passed - 0.6)));

for (const rate of [30, 60, 120]) {
    test.describe(`the picture, at ${rate} frames a second`, () => {
        test('one swipe plays the way to the next scene, and back, in 2 to 2.5 seconds', () => {
            const ways = [0, 1, 2, 3, 4, 5].flatMap(scene => [
                follow(passed => scene + swipe(passed), rate),
                follow(passed => scene + 1 - swipe(passed), rate)
            ]);
            expect(ways.map(way => way.at(-1)?.progress)).toEqual([1, 0, 2, 1, 3, 2, 4, 3, 5, 4, 6, 5]);
            const times = ways.map(way => lasts(way, rate));
            expect(Math.min(...times)).toBeGreaterThan(2);
            expect(Math.max(...times)).toBeLessThan(2.5);
            /* Things move only in the middle of a way, so that part must not be rushed. */
            const middles = ways.map(way => way.filter(({ progress }) => Math.abs((progress % 1) - 0.5) < 0.25).length / rate);
            expect(Math.min(...middles)).toBeGreaterThan(1.1);
            expect(ways.flat().every(({ cut }) => cut === 0)).toBe(true);
        });

        test('three quick swipes do not build up a queue, and none of them is cut', () => {
            const way = follow(passed => swipe(passed) + swipe(passed - 0.55) + swipe(passed - 1.1), rate);
            expect(way.at(-1)?.progress).toBe(3);
            /* The page itself stands after 1.9 seconds. */
            expect(lasts(way, rate)).toBeLessThan(4.1);
            expect(way.every(({ cut }) => cut === 0)).toBe(true);
            /* The scenes that are only passed do not hold the reader back. */
            expect(Math.max(...way.map(({ goal, progress }) => goal - progress))).toBeLessThan(1.2);
        });

        test('a link cuts to the end of the way', () => {
            const way = follow(passed => 6 * swipe(passed), rate);
            const seen = way.filter(({ cut }) => cut === 0).map(({ progress }) => progress);
            expect(seen.filter(progress => progress > 2 && progress < 5)).toEqual([]);
            expect(lasts(way, rate)).toBeLessThan(2.1);
        });

        test('a link that jumps shows the new picture as soon as the old one has faded', () => {
            const way = follow(passed => (passed > 0.5 ? 6 : 0), rate);
            /* The fade itself takes 0.12 seconds; see `story.css`. */
            expect(way.filter(({ cut }) => cut > 0).length / rate).toBeLessThan(0.17);
            expect(way.at(-1)?.progress).toBe(6);
        });

        test('a link that scrolls shows the new picture right after the page has arrived', () => {
            /* As Safari on a Mac logged it: six scenes in a fifth of a second. */
            const way = follow(passed => 6 * (1 - (1 - clamp(passed / 0.21)) ** 3), rate);
            const wait = way.findLastIndex(({ cut }) => cut > 0) / rate;
            expect(wait).toBeGreaterThan(0.12);
            expect(wait).toBeLessThan(0.28);
        });

        test('a slow page is followed as it moves', () => {
            const behind = [0.2, 0.4, 0.9].map(speed =>
                Math.max(...follow(passed => Math.min(3, passed * speed), rate).map(({ goal, progress }) => goal - progress))
            );
            expect(Math.max(...behind)).toBeLessThan(0.1);
        });

        test('a reader who turns back stops the picture at once, and takes it along', () => {
            const way = follow(change, rate).map(({ progress }) => progress);
            /* The page turns after 0.6 seconds. */
            const turned = way[Math.round(0.6 * rate)] ?? 0;
            expect(Math.max(...way) - turned).toBeLessThan(0.06);
            expect(way.at(-1)).toBe(0);
            expect(way.findIndex((progress, frame) => frame > rate && progress === 0) / rate).toBeLessThan(2.4);
        });

        test('a page pulled back a little between two drags does not take the picture back', () => {
            const way = follow(pulledBack, rate).map(({ progress }) => progress);
            expect(way.filter((progress, frame) => progress < (way[frame - 1] ?? 0))).toEqual([]);
            expect(way.at(-1)).toBe(1);
        });
    });

    test.describe(`the words, at ${rate} frames a second`, () => {
        test('change once on every way, and leave their place empty for half a second', () => {
            const changes = [0, 1, 2, 3, 4, 5].flatMap(scene => [
                read(passed => scene + swipe(passed), rate),
                read(passed => scene + 1 - swipe(passed), rate)
            ]);
            expect(changes.map(({ order }) => order)).toEqual(
                [0, 1, 2, 3, 4, 5].flatMap(scene => [
                    [scene, scene + 1],
                    [scene + 1, scene]
                ])
            );
            const empty = changes.map(({ empty: wait }) => wait);
            expect(Math.min(...empty)).toBeGreaterThan(0.05);
            expect(Math.max(...empty)).toBeLessThan(0.5);
        });

        test('the big job is told of until its paper folds', () => {
            const told = readAlong(toSignal, rate).filter(({ isShown, scene }) => isShown && scene === 3).length;
            expect(follow(toSignal, rate)[told]?.progress).toBeGreaterThan(3.37);
        });

        test('the words keep to the picture, however the reader swipes', () => {
            for (const [name, page] of JOURNEYS) {
                const way = follow(page, rate, 7);
                const seen = readAll(way).map((words, frame) => ({ words, at: way[frame] ?? restAt(0) }));
                expect(longest(seen.map(({ at, words }) => isLate(at, words))) / rate, `${name}: late`).toBeLessThan(0.3);
                expect(longest(seen.map(({ at, words }) => isMissing(at, words))) / rate, `${name}: missing`).toBeLessThan(0.15);
                const came = seen.filter(({ words }, frame) => words.isShown && seen[frame - 1]?.words.isShown === false);
                expect(
                    came.filter(({ at, words }) => isBeyond(at, words.scene)),
                    `${name}: only passed`
                ).toEqual([]);
            }
        });

        test('a drag that falls back changes no words where only the camera has moved', () => {
            /* These two end before half way, as in Safari; from further on it would go to the next scene. */
            for (const apart of [0.08, 0.1]) {
                expect(read(drags(apart), rate).order, `${apart} s apart`).toEqual([0, 1]);
            }
            expect(read(passed => 1 + 0.49 * swipe(passed) * (1 - swipe(passed - 1.5)), rate).order).toEqual([1]);
        });

        test('a link shows no words on its way', () => {
            expect(read(passed => 6 * swipe(passed), rate).order).toEqual([0, 6]);
        });

        test('a slow finger never sees two scenes, nor none', () => {
            const slow = read(passed => Math.min(6, passed * 0.5), rate, 14);
            expect(slow.order).toEqual([0, 1, 2, 3, 4, 5, 6]);
            expect(slow.empty).toBeLessThan(0.1);
            const back = read(passed => Math.max(0, 6 - passed * 0.5), rate, 14);
            expect(back.order).toEqual([6, 5, 4, 3, 2, 1, 0]);
        });

        test('a page that rests anywhere shows the words of one scene', () => {
            const places = Array.from({ length: 121 }, (_, index) => index / 20);
            const none = places.filter(place => {
                const on = readAlong(passed => Math.min(place, passed * 2), rate, 5).at(-1);
                const back = readAlong(passed => Math.max(place, 6 - passed * 2), rate, 5).at(-1);
                return on?.isShown !== true || back?.isShown !== true;
            });
            expect(none).toEqual([]);
        });
    });
}

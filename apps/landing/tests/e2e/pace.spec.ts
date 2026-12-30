import { expect, test } from '@playwright/test';

import { followPage, restAt } from '../../src/stage/pace';
import { followWords, wordsAt } from '../../src/stage/words';

import type { Travel } from '../../src/stage/pace';
import type { Words } from '../../src/stage/words';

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

const readAlong = (page: Page, rate: number, seconds = 6): readonly Words[] => {
    let words = wordsAt(page(0));
    return follow(page, rate, seconds).map(travel => {
        words = followWords(words, travel, 1 / rate);
        return words;
    });
};

/** Whose words were shown, one after the other, and the longest time without any, in seconds. */
const read = (page: Page, rate: number, seconds = 6) => {
    const words = readAlong(page, rate, seconds);
    const shown = words.filter(({ isShown }) => isShown).map(({ last }) => last);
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

/** A swipe, and before it has run out another one back. */
const change = (passed: number): number => (passed < 0.6 ? swipe(passed) : swipe(0.6) * (1 - swipe(passed - 0.6)));

for (const rate of [30, 60, 120]) {
    test.describe(`at ${rate} frames a second`, () => {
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
            expect(way.findIndex((progress, frame) => frame > rate && progress === 0) / rate).toBeLessThan(1.6);
        });

        test('the words change once on every way, and leave their place empty for half a second', () => {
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
            const empty = changes.map(change => change.empty);
            expect(Math.min(...empty)).toBeGreaterThan(0.15);
            expect(Math.max(...empty)).toBeLessThan(0.45);
        });

        test('words that would only flash are taken back as they come', () => {
            for (const apart of [0.7, 0.8, 0.9]) {
                const page: Page = passed => swipe(passed) + swipe(passed - apart);
                const told = readAlong(page, rate).filter(({ isShown, last }) => isShown && last === 1).length;
                expect(told / rate).toBeLessThan(0.3);
                expect(read(page, rate).empty).toBeLessThan(0.75);
            }
            /* Who waits a second longer has read them. */
            const slower = read(passed => swipe(passed) + swipe(passed - 1.5), rate);
            expect(slower.order).toEqual([0, 1, 2]);
        });

        test('the big job is told of until its paper folds', () => {
            const page: Page = passed => 3 + swipe(passed);
            const told = readAlong(page, rate).filter(({ isShown, last }) => isShown && last === 3).length;
            expect(follow(page, rate)[told]?.progress).toBeGreaterThan(3.37);
        });

        test('quick swipes show no words of a scene that is only passed, and soon those of the last one', () => {
            const two = read(passed => swipe(passed) + swipe(passed - 0.4), rate);
            expect(two.order).toEqual([0, 2]);
            expect(two.empty).toBeLessThan(0.9);
            expect(read(passed => 6 * swipe(passed), rate).order).toEqual([0, 6]);
        });

        test('a slow finger never sees two scenes, nor none', () => {
            const slow = read(passed => Math.min(6, passed * 0.5), rate, 14);
            expect(slow.order).toEqual([0, 1, 2, 3, 4, 5, 6]);
            expect(slow.empty).toBe(0);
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

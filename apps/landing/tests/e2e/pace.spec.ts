import { expect, test } from '@playwright/test';

import { followPage, isElsewhere, restAt } from '../../src/stage/pace';

import type { Travel } from '../../src/stage/pace';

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
            expect(Math.min(...middles)).toBeGreaterThan(1.2);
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

        test('the new words wait for their scene, but not for the end of the way', () => {
            const ways = [0, 1, 2, 3, 4, 5].map(scene => follow(passed => scene + swipe(passed), rate));
            const waits = ways.map(way => way.findLastIndex(travel => isElsewhere(travel)) / rate);
            expect(Math.min(...waits)).toBeGreaterThan(1);
            expect(Math.max(...waits)).toBeLessThan(1.8);
            /* Not for a moment before, when the page has just come to the new scene and the picture is close behind it. */
            const early = ways.flatMap((way, scene) =>
                way.filter(travel => travel.goal > scene + 0.5 && travel.progress < scene + 0.5 && !isElsewhere(travel))
            );
            expect(early).toEqual([]);
            expect(follow(passed => Math.min(2, passed * 0.9), rate).some(travel => isElsewhere(travel))).toBe(false);
        });
    });
}

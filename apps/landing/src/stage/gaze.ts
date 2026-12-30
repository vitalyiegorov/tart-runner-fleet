import { progressAt } from './measure';
import { followPage, restAt } from './pace';
import { FRESH, followWords, wordsAt } from './words';

import type { Travel } from './pace';
import type { Playground } from './playground';
import type { Words } from './words';

import { isNight } from '@/lib/theme';

type Point = readonly [number, number];

/** Everything the picture eases toward: scroll, light, the probe and the pointer. */
export interface Gaze {
    travel: Travel;
    words: Words;
    night: number;
    queueFresh: number;
    pointer: Point;
    aimed: Point;
}

/** Glides toward a target at the same speed whatever the frame rate. */
const follow = (value: number, target: number, rate: number): number => {
    const next = target + (value - target) * Math.exp(-rate);
    return Math.abs(next - target) < 0.0004 ? target : next;
};

export const createGaze = (): Gaze => ({
    travel: restAt(0),
    words: wordsAt(0),
    night: isNight() ? 1 : 0,
    queueFresh: 1,
    pointer: [0, 0],
    aimed: [0, 0]
});

export const settleGaze = (gaze: Gaze, stops: readonly number[]) => {
    const progress = progressAt(stops, window.scrollY);
    gaze.travel = restAt(progress);
    gaze.words = wordsAt(progress);
};

interface Goal {
    readonly stops: readonly number[];
    readonly playground: Playground;
    readonly delta: number;
}

/** Moves the gaze one frame on. Returns whether it has arrived. */
export const advanceGaze = (gaze: Gaze, { stops, playground, delta }: Goal): boolean => {
    const progress = progressAt(stops, window.scrollY);
    const night = isNight() ? 1 : 0;
    gaze.travel = followPage(gaze.travel, progress, delta);
    gaze.words = followWords(gaze.words, gaze.travel, delta);
    gaze.night = follow(gaze.night, night, delta * 7);
    const fresh = playground.read().isProbeFresh ? 1 : 0;
    gaze.queueFresh = follow(gaze.queueFresh, fresh, delta * 8);
    gaze.pointer = [follow(gaze.pointer[0], gaze.aimed[0], delta * 4), follow(gaze.pointer[1], gaze.aimed[1], delta * 4)];
    return (
        gaze.travel.progress === progress &&
        gaze.words.age >= FRESH &&
        gaze.night === night &&
        gaze.queueFresh === fresh &&
        gaze.pointer[0] === gaze.aimed[0] &&
        gaze.pointer[1] === gaze.aimed[1]
    );
};

import { progressAt } from './measure';

import type { Playground } from './playground';

type Point = readonly [number, number];

/** Everything the picture eases toward: scroll, light, the probe and the pointer. */
export interface Gaze {
    progress: number;
    night: number;
    queueFresh: number;
    pointer: Point;
    aimed: Point;
}

/** Further than any scroll gesture gets in one frame. */
const LEAP = 1.2;

export const DARK = '(prefers-color-scheme: dark)';

const nightNow = (): number => {
    const { theme } = document.documentElement.dataset;
    const isDark = theme === undefined ? window.matchMedia(DARK).matches : theme === 'dark';
    return isDark ? 1 : 0;
};

/** Glides toward a target at the same speed whatever the frame rate. */
const follow = (value: number, target: number, rate: number): number => {
    const next = target + (value - target) * Math.exp(-rate);
    return Math.abs(next - target) < 0.0004 ? target : next;
};

export const createGaze = (): Gaze => ({ progress: 0, night: nightNow(), queueFresh: 1, pointer: [0, 0], aimed: [0, 0] });

export interface Goal {
    readonly stops: readonly number[];
    readonly playground: Playground;
    readonly delta: number;
}

/** Moves the gaze one frame on. Returns whether it has arrived. */
export const advanceGaze = (gaze: Gaze, { stops, playground, delta }: Goal): boolean => {
    const progress = progressAt(stops, window.scrollY);
    const night = nightNow();
    /* A link to another part of the page cuts there, instead of racing through every scene between. */
    gaze.progress = Math.abs(progress - gaze.progress) > LEAP ? progress : follow(gaze.progress, progress, delta * 14);
    gaze.night = follow(gaze.night, night, delta * 7);
    const fresh = playground.read().isProbeFresh ? 1 : 0;
    gaze.queueFresh = follow(gaze.queueFresh, fresh, delta * 8);
    gaze.pointer = [follow(gaze.pointer[0], gaze.aimed[0], delta * 4), follow(gaze.pointer[1], gaze.aimed[1], delta * 4)];
    return (
        gaze.progress === progress &&
        gaze.night === night &&
        gaze.queueFresh === fresh &&
        gaze.pointer[0] === gaze.aimed[0] &&
        gaze.pointer[1] === gaze.aimed[1]
    );
};

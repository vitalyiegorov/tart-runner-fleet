import { SHAPES } from './shapes';

import type { Job } from './job';
import type { Shape } from './shapes';

const job = (shape: Shape, [landed, ended]: readonly [number, number], extra: Partial<Job> = {}): Job => ({
    shape,
    queued: landed - 4.4,
    landed,
    ended,
    deleted: ended + 0.35,
    ...extra
});

/** The opening loop: a quiet, believable minute on one machine. */
export const LOOP_TIME = 30;
const loop: readonly Job[] = [
    job(SHAPES.medium, [0, 13]),
    job(SHAPES.small, [1.4, 8]),
    job(SHAPES.mac, [2.6, 19]),
    job(SHAPES.small, [13, 24.5]),
    job(SHAPES.medium, [18, 27]),
    job(SHAPES.tiny, [23.6, 28])
];

const shift = (source: Job, by: number): Job => ({
    ...source,
    queued: source.queued + by,
    landed: source.landed + by,
    ended: source.ended + by,
    deleted: source.deleted + by
});

/** The jobs of the loop that can be on screen at `now`, in the order they were admitted. */
export const loopJobs = (now: number): readonly Job[] => {
    const round = Math.floor(now / LOOP_TIME);
    return [round - 1, round, round + 1].flatMap(turn => loop.map(entry => shift(entry, turn * LOOP_TIME)));
};

/**
 * The scroll story. Its clock is the scroll position, so every fold, flame and
 * wait below runs backwards when the reader does.
 */
const STORY: readonly Job[] = [
    /* They end almost together: the big job waits, and then it fits. The last to come is the first to go, so no box moves up. */
    job(SHAPES.small, [25, 31.2], { queued: 22.3 }),
    job(SHAPES.medium, [25.8, 31.1], { queued: 22.5 }),
    job(SHAPES.small, [26.6, 31], { queued: 22.7 }),
    job(SHAPES.giant, [40.6, 43.5], { queued: 36.9, deleted: 49 }),
    job(SHAPES.small, [42.6, 57.6]),
    job(SHAPES.medium, [53.2, 57], { queued: 42 })
];

/** The story opens with the size the reader has set, and goes on with the rest. */
export const storyJobs = (own: Shape): readonly Job[] => [job(own, [12, 20], { queued: 9 }), ...STORY];

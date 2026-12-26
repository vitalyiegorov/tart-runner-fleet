import { clamp, mix, ramp } from './ease';
import { GIB_PER_UNIT, HOST } from './shapes';

import type { Shape, Sheet } from './shapes';

/** One run of one shape. Times are seconds on whichever clock drives the scene. */
export interface Job {
    readonly shape: Shape;
    /** The sheet appears in the queue. */
    readonly queued: number;
    /** The folded box touches the mat. */
    readonly landed: number;
    /** The job ends; the box goes dark. */
    readonly ended: number;
    /** The box burns away. Later than `ended` when the evidence is missing. */
    readonly deleted: number;
}

/** Jobs, and the moment on their clock. */
export interface Queue {
    readonly jobs: readonly Job[];
    readonly now: number;
}

/** Where one sheet of paper is and what it is doing, ready for the GPU. */
export interface Pose {
    x: number;
    y: number;
    z: number;
    turn: number;
    tilt: number;
    width: number;
    height: number;
    depth: number;
    sheet: Sheet;
    fold: number;
    glow: number;
    burn: number;
    /** The room it takes on the two rulers, from the moment it is admitted until it is gone. */
    takes: readonly [number, number];
}

/** Later than any clock on this page reaches, and still a number the shaders can carry. */
export const NEVER = 1e9;

export const FOLD_TIME = 2.4;
export const BURN_TIME = 1.7;
const COMPACT_TIME = 0.8;
const HOVER = 2.4;
/* The oldest sheet waits nearest the mat; the others line up behind it. */
const QUEUE = { x: -2.4, y: 5.7, z: -2.4, side: 2.6, rise: 0.4, scale: 0.46, least: 4.4 };

/** How much of its place on the diagonal the job still takes: 1 while it runs, 0 once it is gone. */
const hold = (job: Job, now: number): number => {
    const out = job.deleted + BURN_TIME;
    return 1 - ramp(now, out, out + COMPACT_TIME);
};

/** A job is admitted a fold before it lands. From then on its room is spoken for. */
export const isAdmitted = (job: Job, now: number): boolean => now > job.landed - FOLD_TIME - 1e-6;

export const isLive = (job: Job, now: number): boolean => now > job.queued && now < job.deleted + BURN_TIME + COMPACT_TIME;

export const boxHeight = (shape: Shape): number => 1.05 + shape.cpu * 0.37;

const flicker = (now: number, seed: number): number => 0.94 + 0.06 * Math.sin(now * 2.1 + seed * 7) * Math.sin(now * 1.3 + seed * 3);

const queuePlace = (jobs: readonly Job[], index: number, now: number): number =>
    jobs.reduce((place, job, other) => {
        const waits = now > job.queued ? 1 - ramp(now, job.landed - FOLD_TIME - 0.2, job.landed - FOLD_TIME + 0.6) : 0;
        return other < index ? place + waits : place;
    }, 0);

/**
 * Places every job. Boxes touch corner to corner along the diagonal, so their
 * extents on the two rulers add up exactly the way admission adds CPU and RAM.
 */
export const poseJobs = (jobs: readonly Job[], now: number): Pose[] => {
    let cpu = 0;
    let memory = 0;
    return jobs.map((job, index) => {
        const { shape } = job;
        const width = shape.cpu;
        const depth = shape.memory / GIB_PER_UNIT;
        const spotX = cpu - HOST.cpu / 2 + width / 2;
        const spotZ = HOST.memory / GIB_PER_UNIT / 2 - memory - depth / 2;
        const share = isAdmitted(job, now) ? hold(job, now) : 0;
        cpu += width * share;
        memory += depth * share;

        const since = now - job.landed;
        const call = ramp(since, -FOLD_TIME, -FOLD_TIME + 1);
        const place = queuePlace(jobs, index, now);
        const arrive = ramp(now, job.queued, job.queued + 1.2);
        const bob = Math.sin(now * 0.9 + index * 1.7) * 0.16 * (1 - call);
        /* Small sheets wait a little larger than life, so that their size can be read. */
        const waiting = Math.max(QUEUE.scale, Math.min(1, QUEUE.least / (width + 2 * boxHeight(shape))));
        const scale = mix(waiting, 1, call) * arrive;
        const flight = HOVER * (1 - ramp(since, -0.55, 0));
        return {
            x: mix(QUEUE.x + place * QUEUE.side, spotX, call),
            y: mix(QUEUE.y + place * QUEUE.rise + (1 - arrive) * 6 + bob, flight, call),
            z: mix(QUEUE.z - place * QUEUE.side, spotZ, call),
            turn: (1 - call) * (0.25 + 0.12 * Math.sin(now * 0.5 + index)),
            tilt: (1 - call) * 0.1 + (1 - ramp(since, -1.2, -0.3)) * 0.05,
            width: width * scale,
            height: boxHeight(shape) * scale,
            depth: depth * scale,
            sheet: shape,
            fold: clamp((since + 1.75) / 1.35),
            glow: ramp(since, -0.05, 0.5) * (1 - ramp(now, job.ended, job.ended + 0.45)) * flicker(now, index),
            burn: clamp((now - job.deleted) / BURN_TIME),
            takes: [width * share, depth * share]
        };
    });
};

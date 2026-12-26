import { BURN_TIME, FOLD_TIME, NEVER } from './job';
import { HOST } from './shapes';

import type { Job, Queue } from './job';
import type { Shape } from './shapes';

/** After this long at the head of the queue a job may not be overtaken any more. */
export const PATIENCE = 7;

/** A sheet drifts into the queue for this long before it is considered. */
const SETTLE = 0.9;

export type Verdict = 'running' | 'starting' | 'waiting-fit' | 'waiting-probe' | 'aged' | 'idle';

export interface Usage {
    readonly cpu: number;
    readonly memory: number;
    readonly slots: number;
}

export interface Round {
    readonly jobs: readonly Job[];
    readonly usage: Usage;
    readonly verdict: Verdict;
}

/** A job holds its room from its admission, a fold before it lands, until its box has burned away. */
const takesRoom = (job: Job, now: number): boolean => now > job.landed - FOLD_TIME - 1e-6 && now < job.deleted + BURN_TIME;

const measure = (jobs: readonly Job[], now: number): Usage =>
    jobs
        .filter(job => takesRoom(job, now))
        .reduce((sum, { shape }) => ({ cpu: sum.cpu + shape.cpu, memory: sum.memory + shape.memory, slots: sum.slots + 1 }), {
            cpu: 0,
            memory: 0,
            slots: 0
        });

const fits = (usage: Usage, shape: Shape): boolean =>
    usage.cpu + shape.cpu <= HOST.cpu && usage.memory + shape.memory <= HOST.memory && usage.slots < HOST.slots;

/** Whether a job of this size would be admitted at this moment. */
export const hasRoom = ({ jobs, now }: Queue, shape: Shape): boolean => fits(measure(jobs, now), shape);

const isAged = (job: Job, now: number): boolean => now - job.queued > PATIENCE;

const release = (job: Job, now: number): Job => ({ ...job, deleted: now });

/** Longer for bigger shapes, so the demo shows a mix of short and long runs. */
const runTime = (shape: Shape): number => 4 + shape.cpu * 0.65;

/** A job that has been running for a while when the reader arrives. */
export const running = (shape: Shape, landed: number, ended: number): Job => ({
    shape,
    queued: landed - 5,
    landed,
    ended,
    deleted: NEVER
});

export const enqueue = (jobs: readonly Job[], shape: Shape, now: number): readonly Job[] => [
    ...jobs,
    { shape, queued: now, landed: NEVER, ended: NEVER, deleted: NEVER }
];

/**
 * One pass of the demonstration scheduler. It keeps the three rules the page
 * explains: a job starts only when its whole vector fits, an old job stops
 * being overtaken, and a stale probe neither starts nor deletes anything.
 */
export const schedule = (queue: readonly Job[], now: number, isProbeFresh: boolean): Round => {
    const jobs = queue
        .filter(job => now < job.deleted + BURN_TIME + 1)
        .map(job => (isProbeFresh && now >= job.ended && job.deleted === NEVER ? release(job, now) : job));
    let usage = measure(jobs, now);
    const waiting = jobs.filter(job => job.landed === NEVER).toSorted((a, b) => a.queued - b.queued);

    if (!isProbeFresh) {
        return { jobs, usage, verdict: waiting.length > 0 || jobs.some(job => now >= job.ended) ? 'waiting-probe' : 'running' };
    }

    const started = new Map<Job, Job>();
    for (const job of waiting) {
        const isReady = now - job.queued > SETTLE;
        if (isReady && fits(usage, job.shape)) {
            const landed = now + FOLD_TIME;
            started.set(job, { ...job, landed, ended: landed + runTime(job.shape) });
            usage = { cpu: usage.cpu + job.shape.cpu, memory: usage.memory + job.shape.memory, slots: usage.slots + 1 };
        } else if (isAged(job, now)) {
            break;
        }
    }
    const placed = [...jobs.filter(job => job.landed < NEVER), ...started.values(), ...waiting.filter(job => !started.has(job))];
    const heldUp = waiting.find(job => !started.has(job) && now - job.queued > SETTLE);
    if (heldUp !== undefined) {
        return { jobs: placed, usage, verdict: isAged(heldUp, now) ? 'aged' : 'waiting-fit' };
    }
    if (placed.some(job => now < job.landed)) {
        return { jobs: placed, usage, verdict: 'starting' };
    }
    return { jobs: placed, usage, verdict: usage.slots > 0 ? 'running' : 'idle' };
};

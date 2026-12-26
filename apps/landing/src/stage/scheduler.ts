import { BURN_TIME, FOLD_TIME, NEVER, isAdmitted } from './job';
import { HOST } from './shapes';

import type { Job, Queue } from './job';
import type { Shape } from './shapes';

/** After this long at the head of the queue a job may not be overtaken any more. */
export const PATIENCE = 7;

/** A sheet drifts into the queue for this long before it is considered. */
const SETTLE = 0.9;

export interface Usage {
    readonly cpu: number;
    readonly memory: number;
    readonly slots: number;
}

export interface Round {
    readonly jobs: readonly Job[];
    readonly usage: Usage;
    /** The room taken once the sheets still drifting into the queue have had their turn. */
    readonly pledged: Usage;
    /** Whether a job has waited so long that nothing may overtake it. */
    readonly isAged: boolean;
}

/** A job holds its room from its admission until its box has burned away. */
const takesRoom = (job: Job, now: number): boolean => isAdmitted(job, now) && now < job.deleted + BURN_TIME;

export const measure = ({ jobs, now }: Queue): Usage =>
    jobs
        .filter(job => takesRoom(job, now))
        .reduce((sum, { shape }) => ({ cpu: sum.cpu + shape.cpu, memory: sum.memory + shape.memory, slots: sum.slots + 1 }), {
            cpu: 0,
            memory: 0,
            slots: 0
        });

export const fits = (usage: Usage, shape: Shape): boolean =>
    usage.cpu + shape.cpu <= HOST.cpu && usage.memory + shape.memory <= HOST.memory && usage.slots < HOST.slots;

const isOld = (job: Job, now: number): boolean => now - job.queued > PATIENCE;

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
    let usage = measure({ jobs, now });
    const waiting = jobs.filter(job => job.landed === NEVER);

    if (!isProbeFresh) {
        return { jobs, usage, pledged: usage, isAged: false };
    }

    let pledged = usage;
    const started = new Map<Job, Job>();
    for (const job of waiting) {
        if (fits(pledged, job.shape)) {
            pledged = { cpu: pledged.cpu + job.shape.cpu, memory: pledged.memory + job.shape.memory, slots: pledged.slots + 1 };
            /* The queue is in order of arrival: every job that is ready comes before the ones that are not. */
            if (now - job.queued > SETTLE) {
                const landed = now + FOLD_TIME;
                started.set(job, { ...job, landed, ended: landed + runTime(job.shape) });
                usage = pledged;
            }
        } else if (isOld(job, now)) {
            break;
        }
    }
    const left = waiting.filter(job => !started.has(job));
    return {
        jobs: [...jobs.filter(job => job.landed < NEVER), ...started.values(), ...left],
        usage,
        pledged,
        isAged: left.some(job => isOld(job, now))
    };
};

import { BURN_TIME, NEVER } from './job';
import { enqueue, fits, running, schedule } from './scheduler';
import { HOST, SHAPES } from './shapes';

import type { Job, Queue } from './job';
import type { Round, Usage } from './scheduler';
import type { Shape } from './shapes';

export interface Reading {
    readonly usage: Usage;
    /** The room that is taken, and what the jobs just queued are about to take. */
    readonly pledged: Usage;
    readonly waiting: number;
    /** Whether a job has waited so long that nothing may overtake it. */
    readonly isAged: boolean;
    readonly isProbeFresh: boolean;
    /** The size the reader is setting up. The picture shows where it would stand. */
    readonly draft: Shape;
    /** The oldest job still waiting for room. */
    readonly next: Shape | undefined;
    /** The job whose machine is being made right now. */
    readonly making: Shape | undefined;
    /** The jobs that hold room on the host, in the order they were admitted. */
    readonly holding: readonly Shape[];
}

export interface Playground {
    readonly choose: (shape: Shape) => void;
    readonly add: () => void;
    readonly toggleProbe: () => void;
    /** Moves the demonstration on by `delta` seconds, on a clock of its own. */
    readonly tick: (delta: number) => Queue;
    readonly read: () => Reading;
    readonly subscribe: (listener: () => void) => () => void;
}

export const MAX_WAITING = 4;

/** One job is running, and what is left is exactly the size the reader starts with: their first press runs it. */
const OPENING: readonly Job[] = [running(SHAPES.medium, -5, 18)];

const describe = ({ jobs, usage, pledged, isAged }: Round, now: number) => ({
    usage,
    pledged,
    isAged,
    waiting: jobs.filter(job => job.landed === NEVER).length,
    next: jobs.find(job => job.landed === NEVER)?.shape,
    making: jobs.find(job => job.landed < NEVER && now < job.landed)?.shape,
    holding: jobs.filter(job => job.landed < NEVER && now < job.deleted + BURN_TIME).map(job => job.shape)
});

export const FIRST_READING: Reading = {
    ...describe(schedule(OPENING, 0, true), 0),
    isProbeFresh: true,
    draft: SHAPES.giant
};

const count = (value: number, one: string, many: string): readonly string[] =>
    value > 0 ? [`${value} more ${value === 1 ? one : many}`] : [];

/** What a job of this size would still need on the host, in words. Empty when it fits. */
export const missing = ({ usage }: Reading, shape: Shape): string => {
    const size = [
        ...count(usage.cpu + shape.cpu - HOST.cpu, 'CPU', 'CPUs'),
        ...count(usage.memory + shape.memory - HOST.memory, 'GiB', 'GiB')
    ].join(' and ');
    return size === '' && usage.slots >= HOST.slots ? 'a job to finish' : size;
};

/** Whether the size the reader has set up would start at once. */
export const canStart = (reading: Reading): boolean => reading.isProbeFresh && !reading.isAged && fits(reading.pledged, reading.draft);

const signature = ({ usage, waiting, isAged, isProbeFresh, draft, next, making, holding }: Reading): string =>
    [
        usage.cpu,
        usage.memory,
        waiting,
        isAged,
        isProbeFresh,
        draft.label,
        next?.label,
        making?.label,
        ...holding.map(shape => shape.label)
    ].join(' ');

export const createPlayground = (): Playground => {
    const listeners = new Set<() => void>();
    let jobs = OPENING;
    let clock = 0;
    let reading = FIRST_READING;

    const publish = (next: Reading) => {
        if (signature(next) !== signature(reading)) {
            reading = next;
            listeners.forEach(listener => {
                listener();
            });
        }
    };
    const run = (isProbeFresh: boolean) => {
        const round = schedule(jobs, clock, isProbeFresh);
        ({ jobs } = round);
        publish({ ...reading, ...describe(round, clock), isProbeFresh });
    };

    return {
        choose: draft => {
            publish({ ...reading, draft });
        },
        add: () => {
            if (reading.waiting < MAX_WAITING) {
                jobs = enqueue(jobs, reading.draft, clock);
                run(reading.isProbeFresh);
            }
        },
        toggleProbe: () => {
            run(!reading.isProbeFresh);
        },
        tick: delta => {
            if (delta > 0) {
                clock += delta;
                run(reading.isProbeFresh);
            }
            return { jobs, now: clock };
        },
        read: () => reading,
        subscribe: listener => {
            listeners.add(listener);
            return () => {
                listeners.delete(listener);
            };
        }
    };
};

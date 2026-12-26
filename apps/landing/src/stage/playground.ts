import { BURN_TIME, NEVER } from './job';
import { enqueue, running, schedule } from './scheduler';
import { HOST, SHAPES } from './shapes';

import type { Job } from './job';
import type { Round, Usage, Verdict } from './scheduler';
import type { Shape } from './shapes';

export interface Reading {
    readonly usage: Usage;
    readonly waiting: number;
    readonly verdict: Verdict;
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
    /** Advances the demonstration to `now` seconds and returns its jobs. */
    readonly tick: (now: number) => readonly Job[];
    readonly read: () => Reading;
    readonly subscribe: (listener: () => void) => () => void;
}

export const MAX_WAITING = 4;

/** One job is running, and what is left is exactly the size the reader starts with: their first press runs it. */
const open = (now: number): readonly Job[] => [running(SHAPES.medium, now - 5, now + 18)];

const describe = ({ jobs, usage, verdict }: Round, now: number) => ({
    usage,
    verdict,
    waiting: jobs.filter(job => job.landed === NEVER).length,
    next: jobs.find(job => job.landed === NEVER)?.shape,
    making: jobs.find(job => job.landed < NEVER && now < job.landed)?.shape,
    holding: jobs.filter(job => job.landed < NEVER && now < job.deleted + BURN_TIME).map(job => job.shape)
});

export const FIRST_READING: Reading = {
    ...describe(schedule(open(0), 0, true), 0),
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

const signature = ({ usage, waiting, verdict, isProbeFresh, draft, next, making, holding }: Reading): string =>
    [
        usage.cpu,
        usage.memory,
        waiting,
        verdict,
        isProbeFresh,
        draft.label,
        next?.label,
        making?.label,
        ...holding.map(shape => shape.label)
    ].join(' ');

export const createPlayground = (): Playground => {
    const listeners = new Set<() => void>();
    let jobs: readonly Job[] = [];
    let clock = 0;
    let hasOpened = false;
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
        tick: now => {
            clock = now;
            if (!hasOpened) {
                hasOpened = true;
                jobs = open(now);
            }
            run(reading.isProbeFresh);
            return jobs;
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

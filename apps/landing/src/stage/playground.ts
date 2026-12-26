import { NEVER } from './job';
import { enqueue, schedule } from './scheduler';
import { SHAPES } from './shapes';

import type { Job } from './job';
import type { Round, Usage, Verdict } from './scheduler';
import type { Shape } from './shapes';

export interface Reading {
    readonly usage: Usage;
    readonly waiting: number;
    readonly verdict: Verdict;
    readonly isProbeFresh: boolean;
}

export interface Playground {
    readonly add: (shape: Shape) => void;
    readonly toggleProbe: () => void;
    /** Advances the demonstration to `now` seconds and returns its jobs. */
    readonly tick: (now: number) => readonly Job[];
    readonly read: () => Reading;
    readonly subscribe: (listener: () => void) => () => void;
}

export const MAX_WAITING = 5;
const NOTHING: Usage = { cpu: 0, memory: 0, slots: 0 };
export const FIRST_READING: Reading = { usage: NOTHING, waiting: 0, verdict: 'idle', isProbeFresh: true };

const isSame = (a: Reading, b: Reading): boolean =>
    a.usage.cpu === b.usage.cpu &&
    a.usage.memory === b.usage.memory &&
    a.usage.slots === b.usage.slots &&
    a.waiting === b.waiting &&
    a.verdict === b.verdict &&
    a.isProbeFresh === b.isProbeFresh;

export const createPlayground = (): Playground => {
    const listeners = new Set<() => void>();
    let jobs: readonly Job[] = [];
    let clock = 0;
    let hasOpened = false;
    let reading = FIRST_READING;

    const publish = (round: Round, isProbeFresh: boolean) => {
        const next = {
            usage: round.usage,
            verdict: round.verdict,
            waiting: round.jobs.filter(job => job.landed === NEVER).length,
            isProbeFresh
        };
        if (!isSame(reading, next)) {
            reading = next;
            listeners.forEach(listener => {
                listener();
            });
        }
    };
    const run = (isProbeFresh: boolean) => {
        const round = schedule(jobs, clock, isProbeFresh);
        ({ jobs } = round);
        publish(round, isProbeFresh);
    };

    return {
        add: shape => {
            if (reading.waiting < MAX_WAITING) {
                jobs = enqueue(jobs, shape, clock);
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
                jobs = enqueue(enqueue(jobs, SHAPES.medium, now), SHAPES.small, now + 0.4);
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

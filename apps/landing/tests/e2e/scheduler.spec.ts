import { expect, test } from '@playwright/test';

import { NEVER, isLive, poseJobs } from '../../src/stage/job';
import { PATIENCE, enqueue, schedule } from '../../src/stage/scheduler';
import { LOOP_TIME, STORY, loopJobs } from '../../src/stage/script';
import { HOST, SHAPES, SHAPE_LIST } from '../../src/stage/shapes';
import { storyClock } from '../../src/stage/story-clock';

import type { Job } from '../../src/stage/job';

const runningAt = (jobs: readonly Job[], now: number) => jobs.filter(job => job.landed <= now && now < job.deleted);
const sum = (jobs: readonly Job[], read: (job: Job) => number) => jobs.reduce((total, job) => total + read(job), 0);

const expectWithinHost = (jobs: readonly Job[], now: number) => {
    const running = runningAt(jobs, now);
    expect(sum(running, job => job.shape.cpu)).toBeLessThanOrEqual(HOST.cpu);
    expect(sum(running, job => job.shape.memory)).toBeLessThanOrEqual(HOST.memory);
    expect(running.length).toBeLessThanOrEqual(HOST.slots);
};

/** Runs the demonstration for `until` seconds in steps of a tenth. */
const play = (start: readonly Job[], until: number, isProbeFresh = true) => {
    let jobs = start;
    for (let now = 0; now <= until; now += 0.1) {
        ({ jobs } = schedule(jobs, now, isProbeFresh));
        expectWithinHost(jobs, now);
    }
    return jobs;
};

test.describe('the picture never shows what the fleet would refuse', () => {
    test('the scripted scenes stay inside the host', () => {
        for (let now = 0; now < LOOP_TIME; now += 0.1) {
            expectWithinHost(loopJobs(now), now);
        }
        for (let progress = 0; progress <= 6; progress += 0.01) {
            expectWithinHost(STORY, storyClock(progress));
        }
    });

    test('the queue admits only what fits, in every order of shapes', () => {
        SHAPE_LIST.forEach((_, first) => {
            const order = [...SHAPE_LIST.slice(first), ...SHAPE_LIST.slice(0, first)];
            const queue = order.reduce<readonly Job[]>((jobs, shape) => enqueue(jobs, shape, 0), []);
            expect(play(queue, 160)).toEqual([]);
        });
    });

    test('an old big job is no longer overtaken', () => {
        const running = schedule(enqueue([], SHAPES.mac, 0), 1, true).jobs;
        const withGiant = enqueue(running, SHAPES.giant, 1);
        const young = schedule(enqueue(withGiant, SHAPES.small, 1), 2.5, true);
        expect(young.jobs.filter(job => job.shape === SHAPES.small && job.landed < NEVER)).toHaveLength(1);

        const late = 1 + PATIENCE + 0.5;
        const old = schedule(enqueue(withGiant, SHAPES.small, late - 1), late, true);
        expect(old.verdict).toBe('aged');
        expect(old.jobs.filter(job => job.shape === SHAPES.small && job.landed < NEVER)).toHaveLength(0);
    });

    test('a stale probe starts nothing and deletes nothing', () => {
        const { jobs } = schedule(enqueue([], SHAPES.small, 0), 1, true);
        const later = schedule(enqueue(jobs, SHAPES.tiny, 2), 60, false);
        expect(later.verdict).toBe('waiting-probe');
        expect(later.jobs.every(job => job.deleted === NEVER)).toBe(true);
        expect(later.jobs.filter(job => job.landed < NEVER)).toHaveLength(1);
    });

    test('boxes stand corner to corner, so the rulers read the sums', () => {
        const now = 6;
        const jobs = loopJobs(now).filter(job => isLive(job, now));
        const standing = poseJobs(jobs, now).filter(pose => pose.y < 0.01);
        expect(standing.length).toBeGreaterThan(2);
        standing.slice(1).forEach((pose, index) => {
            const before = standing[index];
            expect(pose.x - pose.width / 2).toBeCloseTo((before?.x ?? 0) + (before?.width ?? 0) / 2, 5);
            expect(pose.z + pose.depth / 2).toBeCloseTo((before?.z ?? 0) - (before?.depth ?? 0) / 2, 5);
        });
    });
});

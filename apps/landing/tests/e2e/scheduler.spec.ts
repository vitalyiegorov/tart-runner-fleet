import { expect, test } from '@playwright/test';

import { composeEncore } from '../../src/stage/encore';
import { FOLD_TIME, NEVER, isLive, poseJobs } from '../../src/stage/job';
import { drawMarks } from '../../src/stage/marks';
import { FIRST_READING, createPlayground } from '../../src/stage/playground';
import { PATIENCE, enqueue, schedule } from '../../src/stage/scheduler';
import { LOOP_TIME, loopJobs, storyJobs } from '../../src/stage/script';
import { CPU_CHOICES, HOST, MEMORY_CHOICES, SHAPES, SHAPE_LIST, declareShape } from '../../src/stage/shapes';
import { storyClock } from '../../src/stage/story-clock';

import type { Job } from '../../src/stage/job';

const runningAt = (jobs: readonly Job[], now: number) => jobs.filter(job => job.landed <= now && now < job.deleted);
const sum = (jobs: readonly Job[], read: (job: Job) => number) => jobs.reduce((total, job) => total + read(job), 0);

const isWithinHost = (jobs: readonly Job[], now: number) => {
    const running = runningAt(jobs, now);
    return (
        sum(running, job => job.shape.cpu) <= HOST.cpu &&
        sum(running, job => job.shape.memory) <= HOST.memory &&
        running.length <= HOST.slots
    );
};

/** Every tenth of a second at which the picture shows more than the host has. */
const overfullAt = (jobsAt: (now: number) => readonly Job[], until: number) =>
    Array.from({ length: Math.ceil(until * 10) }, (_, tick) => tick / 10).filter(now => !isWithinHost(jobsAt(now), now));

/** Runs the demonstration for `until` seconds in steps of a tenth. */
const play = (start: readonly Job[], until: number, isProbeFresh = true) => {
    let jobs = start;
    const overfull = overfullAt(now => {
        ({ jobs } = schedule(jobs, now, isProbeFresh));
        return jobs;
    }, until);
    expect(overfull).toEqual([]);
    return jobs;
};

test.describe('the picture never shows what the fleet would refuse', () => {
    test('the scripted scenes stay inside the host, whatever size the reader sets', () => {
        expect(overfullAt(loopJobs, LOOP_TIME)).toEqual([]);
        const steps = Array.from({ length: 601 }, (_, step) => step / 100);
        const sizes = CPU_CHOICES.flatMap(cpu => MEMORY_CHOICES.map(memory => declareShape(cpu, memory)));
        const overfull = sizes.flatMap(size => {
            const jobs = storyJobs(size);
            return steps.filter(progress => !isWithinHost(jobs, storyClock(progress))).map(progress => `${size.name} at ${progress}`);
        });
        expect(overfull).toEqual([]);
    });

    test('the queue admits only what fits, in every order of shapes', () => {
        SHAPE_LIST.forEach((_, first) => {
            const order = [...SHAPE_LIST.slice(first), ...SHAPE_LIST.slice(0, first)];
            const queue = order.reduce<readonly Job[]>((jobs, shape) => enqueue(jobs, shape, 0), []);
            expect(play(queue, 160)).toEqual([]);
        });
    });

    test('the first job a reader queues starts at once', () => {
        const playground = createPlayground();
        playground.tick(100);
        playground.add();
        playground.tick(101);
        expect(playground.read()).toMatchObject({ making: FIRST_READING.draft, next: undefined, waiting: 0 });
    });

    test('the last scene runs the size the reader set, one machine at a time', () => {
        const own = declareShape(6, 20);
        const at = (seconds: number) =>
            composeEncore({ seconds, own, night: 0, pointer: [0, 0], aspect: 1.6, isTall: false, height: 900 }).poses.filter(
                pose => pose.burn < 1
            );
        const minute = Array.from({ length: 600 }, (_, tick) => at(tick / 10));
        expect(minute.every(poses => poses.length <= 1 && poses.every(({ sheet }) => sheet === own))).toBe(true);
        expect(minute.some(([pose]) => pose !== undefined && pose.glow > 0.8)).toBe(true);
        expect(minute.some(([pose]) => pose !== undefined && pose.burn > 0)).toBe(true);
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
});

test.describe('the mat reads what admission counts', () => {
    test('room promised to a job in the making is not offered to the next one', () => {
        const [medium, giant] = [SHAPES.medium, SHAPES.giant].map((shape, index): Job => {
            const landed = index * 10;
            return { shape, queued: landed - 5, landed, ended: NEVER, deleted: NEVER };
        });
        const labelsAt = (now: number) =>
            drawMarks(
                poseJobs(
                    [medium, giant].filter(job => job !== undefined),
                    now
                ),
                { shape: SHAPES.medium, show: 1, held: 1, isNamed: false },
                0
            ).map(({ sheet }) => sheet?.label);
        expect(labelsAt(10 - FOLD_TIME - 0.5)).toContain('fits');
        expect(labelsAt(10 - FOLD_TIME / 2)).toEqual(['admitted']);
        expect(labelsAt(11)).toEqual([]);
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

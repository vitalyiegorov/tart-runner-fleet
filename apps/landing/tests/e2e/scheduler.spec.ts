import { expect, test } from '@playwright/test';

import { compose } from '../../src/stage/compose';
import { composeEncore } from '../../src/stage/encore';
import { BURN_TIME, FOLD_TIME, NEVER, isLive, poseJobs } from '../../src/stage/job';
import { drawMarks } from '../../src/stage/marks';
import { FIRST_READING, canStart, createPlayground } from '../../src/stage/playground';
import { PATIENCE, enqueue, fits, measure, schedule } from '../../src/stage/scheduler';
import { LOOP_TIME, loopJobs, storyJobs } from '../../src/stage/script';
import { CPU_CHOICES, HOST, MEMORY_CHOICES, SHAPES, SHAPE_LIST, STORY_SHEETS, declareShape } from '../../src/stage/shapes';
import { storyClock } from '../../src/stage/story-clock';

import type { Job } from '../../src/stage/job';
import type { Shape } from '../../src/stage/shapes';

/** A machine takes its room from the moment it is made until it is gone. */
const runningAt = (jobs: readonly Job[], now: number) => jobs.filter(job => job.landed - FOLD_TIME < now && now < job.deleted + BURN_TIME);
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

/** The sheets lying beside the free room and a job of this shape on an empty mat. */
const sheetsFor = (shape: Shape, doesFit: boolean) => {
    const usage = { cpu: 0, memory: 0, slots: 0 };
    return drawMarks([], { shape, usage, doesFit, show: 1, held: 1, isNamed: false }, 0).map(({ sheet }) => sheet?.label);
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
        playground.add();
        expect(playground.read().waiting).toBe(1);
        playground.tick(0);
        expect(playground.read().waiting).toBe(1);
        playground.tick(1);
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

        expect(young.isAged).toBe(false);

        const late = 1 + PATIENCE + 0.5;
        const old = schedule(enqueue(withGiant, SHAPES.small, late - 1), late, true);
        expect(old.isAged).toBe(true);
        expect(old.jobs.filter(job => job.shape === SHAPES.small && job.landed < NEVER)).toHaveLength(0);
    });

    test('a job that grew old behind another is not overtaken either', () => {
        const running = schedule(enqueue([], SHAPES.medium, 0), 1, true).jobs;
        const queue = [SHAPES.large, SHAPES.giant].reduce((jobs, shape) => enqueue(jobs, shape, 1), running);
        const late = 1 + PATIENCE + 0.5;
        const { jobs, isAged } = schedule(enqueue(queue, SHAPES.tiny, late - 1), late, true);
        expect(isAged).toBe(true);
        expect(jobs.filter(job => job.landed === NEVER).map(job => job.shape)).toEqual([SHAPES.giant, SHAPES.tiny]);
    });

    test('a stale probe starts nothing and deletes nothing', () => {
        const { jobs } = schedule(enqueue([], SHAPES.small, 0), 1, true);
        const later = schedule(enqueue(jobs, SHAPES.tiny, 2), 60, false);
        expect(later.jobs.every(job => job.deleted === NEVER)).toBe(true);
        expect(later.jobs.filter(job => job.landed < NEVER)).toHaveLength(1);
    });
});

test.describe('a size is said to fit', () => {
    test('only when it would start at once', () => {
        const playground = createPlayground();
        const order = (cpu: number, memory: number) => {
            playground.choose(declareShape(cpu, memory));
        };
        expect(canStart(playground.read())).toBe(true);
        playground.toggleProbe();
        expect(canStart(playground.read())).toBe(false);
        playground.toggleProbe();
        order(10, 4);
        expect(canStart(playground.read())).toBe(false);
        order(1, 2);
        Array.from({ length: HOST.slots - 1 }).forEach(() => {
            playground.add();
        });
        playground.tick(1);
        expect(playground.read().usage).toEqual({ cpu: 7, memory: 14, slots: HOST.slots });
        expect(canStart(playground.read())).toBe(false);
    });

    test('does not offer room that a job queued just before will take', () => {
        const playground = createPlayground();
        playground.add();
        playground.choose(declareShape(6, 16));
        expect(canStart(playground.read())).toBe(false);
        playground.add();
        playground.tick(1);
        expect(playground.read()).toMatchObject({ making: SHAPES.giant, waiting: 1 });
    });

    test('a job too big for the room does not keep a smaller one from it', () => {
        const playground = createPlayground();
        playground.choose(declareShape(10, 4));
        playground.add();
        playground.choose(SHAPES.giant);
        expect(canStart(playground.read())).toBe(true);
        playground.add();
        playground.tick(1);
        expect(playground.read()).toMatchObject({ making: SHAPES.giant, waiting: 1 });
    });
});

test.describe('the mat reads what admission counts', () => {
    test('the scripted wait ends when the big job is admitted, and every word of it is printed ahead', () => {
        const printed = new Set(STORY_SHEETS.map(({ name, label }) => `${name} ${label}`));
        const wrong = Array.from({ length: 580 }, (_, step) => step / 100).flatMap(progress => {
            const { marks } = compose({
                progress,
                seconds: 0,
                loop: 0,
                night: 0,
                pointer: [0, 0],
                aspect: 1.6,
                measure: { stops: [], rooms: [], isTall: false },
                queue: { jobs: [], now: 0 },
                canStart: true,
                queueFresh: 1,
                own: SHAPES.giant
            });
            const words = marks.flatMap(({ sheet }) => (sheet === null ? [] : [`${sheet.name} ${sheet.label}`]));
            const isAdmitted = runningAt(storyJobs(SHAPES.giant).slice(1), storyClock(progress)).some(
                ({ shape }) => shape === SHAPES.giant
            );
            const isStillWaiting = isAdmitted && words.some(word => /waits|fits/u.test(word));
            return [...words.filter(word => !printed.has(word)), ...(isStillWaiting ? ['waits'] : [])].map(
                word => `${word} at ${progress}`
            );
        });
        expect(wrong).toEqual([]);
    });

    test('room promised to a job in the making is not offered to the next one', () => {
        const [medium, giant] = [SHAPES.medium, SHAPES.giant].map((shape, index): Job => {
            const landed = index * 10;
            return { shape, queued: landed - 5, landed, ended: NEVER, deleted: NEVER };
        });
        const jobs = [medium, giant].filter(job => job !== undefined);
        const labelsAt = (now: number) => {
            const usage = measure({ jobs, now });
            const wish = { shape: SHAPES.medium, usage, doesFit: fits(usage, SHAPES.medium), show: 1, held: 1, isNamed: false };
            return drawMarks(poseJobs(jobs, now), wish, 0).map(({ sheet }) => sheet?.label);
        };
        expect(labelsAt(10 - FOLD_TIME - 0.5)).toContain('fits');
        expect(labelsAt(10 - FOLD_TIME)).toEqual(['admitted']);
        expect(labelsAt(10 - FOLD_TIME / 2)).toEqual(['admitted']);
        expect(labelsAt(11)).toEqual([]);
    });

    test('names the free room only beside a job that is too big for it', () => {
        expect(sheetsFor(SHAPES.giant, true)).toEqual([undefined, 'fits']);
        expect(sheetsFor(SHAPES.giant, false)).toEqual([undefined, 'waits']);
        expect(sheetsFor(declareShape(14, 4), false)).toEqual(['free', 'waits']);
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

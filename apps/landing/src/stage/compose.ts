import { aim, blendRooms, blendShots } from './camera';
import { mix, mixAll, ramp } from './ease';
import { TRAY_REACH, TRAY_REST } from './frame';
import { NEVER, isLive, poseJobs } from './job';
import { drawMarks } from './marks';
import { OPEN } from './measure';
import { fits, measure as usageOf } from './scheduler';
import { TURN, loopJobs, storyJobs } from './script';
import { LINUX, MACHINE, PARCELS, SHAPES } from './shapes';
import { SCENES, SHOTS, storyClock, storyFresh } from './story-clock';

import type { Room, Shot } from './camera';
import type { Frame, Machine } from './frame';
import type { Job, Pose, Queue } from './job';
import type { Measure } from './measure';
import type { Shape } from './shapes';
import type { SceneName } from './story-clock';

interface Moment {
    readonly progress: number;
    readonly seconds: number;
    /** How long the opening loop has run. */
    readonly loop: number;
    readonly night: number;
    readonly pointer: readonly [number, number];
    readonly aspect: number;
    readonly measure: Measure;
    readonly queue: Queue;
    /** Whether the size the reader is setting up would start at once. */
    readonly canStart: boolean;
    readonly queueFresh: number;
    /** The size the reader is setting up, while it is still growing or shrinking to it. */
    readonly own: Shape;
}

const HERO_START = 5;
/** Here the opening boxes let go of the mat, and from here on none of them is in the picture. */
export const HERO_LIFT = 0.08;
export const HERO_GONE = 0.7;
const SECOND = 17.4;
const FAR = 40;
const QUEUE_MARKS = 5.4;
const DAY: Frame['ground'] = [0.8148, 0.8714, 0.8388];
const NIGHT: Frame['ground'] = [0.003, 0.0075, 0.0075];

const pose = (jobs: readonly Job[], now: number): readonly Pose[] => {
    const live = jobs.filter(job => isLive(job, now));
    return live.length === 0 ? [] : poseJobs(live, now);
};

/** The lanterns let go of the mat and float out of the picture. `gone` runs from 0 to 1. */
const lift = (jobs: readonly Job[], now: number, gone: number): readonly Pose[] => {
    if (gone >= 1) {
        return [];
    }
    const poses = pose(jobs, now);
    poses.forEach((entry, index) => {
        const rise = Math.max(0, gone * 1.35 - index * 0.06) ** 2;
        entry.y += rise * 30;
        entry.turn += rise * (index % 2 === 0 ? 0.9 : -0.7);
        entry.tilt += rise * 0.15;
    });
    return poses;
};

const GUESTS: readonly Job[] = [{ shape: SHAPES.large, queued: -5, landed: 0, ended: NEVER, deleted: NEVER }];

const guestPoses = (show: number, x: number, seconds: number): readonly Pose[] =>
    show <= 0 ? [] : poseJobs(GUESTS, 100 + seconds).map(entry => Object.assign(entry, { x: entry.x + x }));

const PARCEL_HEIGHTS = [2.2, 2.5, 1.9] as const;

/** What the drawer holds: plain parcels, sliding out with it. */
const parcelPoses = (drawer: number, x: number): readonly Pose[] =>
    drawer <= 0
        ? []
        : PARCELS.map((sheet, index) => ({
              x: x + (index - 1) * 2.75,
              y: -0.8,
              z: TRAY_REST + 0.6 + drawer * TRAY_REACH,
              turn: 0,
              tilt: 0,
              width: 2.6,
              height: (PARCEL_HEIGHTS[index] ?? 0) * ramp(drawer, 0.6, 1),
              depth: 4.2,
              sheet,
              fold: 1,
              glow: 0,
              burn: 0,
              takes: [0, 0]
          }));

/** The first sheet folds up close, before the camera steps back to show what it covers. */
const FOLD: Shot = { target: [-1.2, 1.9, 1.2], width: 21.5, height: 17.5, azimuth: Math.PI / 4 + 0.04, elevation: 0.7, rise: 0 };

/** When the camera leaves a scene and is at the next, where that is not the usual part of the way. */
const MOVES: Readonly<Partial<Record<SceneName, readonly [number, number]>>> = {
    /* The view from above stays until the big job has landed where it was waiting. */
    turn: [0.5, 0.92],
    /* The first machine is back in the middle before the second one has left. */
    keep: [0.22, 0.66]
};

const shotAt = (progress: number, isTall: boolean, rooms: readonly Room[]): readonly [Shot, Room] => {
    const from = Math.min(Math.floor(progress), SCENES.length - 1);
    const to = Math.min(from + 1, SCENES.length - 1);
    const [begin, end] = MOVES[SCENES[from] ?? 'hero'] ?? [0.22, 0.76];
    const amount = ramp(progress - from, begin, end);
    const near = SHOTS[SCENES[from] ?? 'hero'][isTall ? 'tall' : 'wide'];
    const far = SHOTS[SCENES[to] ?? 'hero'][isTall ? 'tall' : 'wide'];
    const close = ramp(progress, 0.42, 0.6) * (1 - ramp(progress, 0.74, 0.95));
    return [blendShots(blendShots(near, far, amount), FOLD, close), blendRooms(rooms[from] ?? OPEN, rooms[to] ?? OPEN, amount)];
};

/** From above, a waiting sheet would hide the mat, and its size would argue with the footprint drawn there. */
const clearView = (poses: readonly Pose[], fromAbove: number): readonly Pose[] => {
    poses.forEach(entry => {
        const size = 1 - fromAbove * ramp(entry.y, 2.4, 5);
        entry.width *= size;
        entry.height *= size;
        entry.depth *= size;
    });
    return poses;
};

/** The mat says that the big job waits until what it waits for burns, and that it fits until its paper comes down. */
const tellTurn = (now: number, doesFit: boolean): number =>
    doesFit
        ? ramp(now, TURN.free - 0.5, TURN.free) * (1 - ramp(now, TURN.admitted - 0.6, TURN.admitted))
        : 1 - ramp(now, TURN.ended + 0.6, TURN.ended + 1.2);

/** Everything the page shows at one scroll position and one moment, as plain data. */
export const compose = (moment: Moment): Frame => {
    const { progress, seconds, loop, night, pointer, measure } = moment;
    const [shot, room] = shotAt(progress, measure.isTall, measure.rooms);
    const show = ramp(progress, 4.25, 4.72) * (1 - ramp(progress, 5.3, 5.54));
    const secondX = mix(FAR, SECOND, show);
    const machines: readonly Machine[] = [
        { origin: [0, 0, 0], graphite: 0, show: 1, name: MACHINE },
        ...(show > 0 ? [{ origin: [secondX, 0, 0] as const, graphite: 1, show, name: LINUX }] : [])
    ];
    const drawer = ramp(progress, 4.6, 4.86) * (1 - ramp(progress, 5.2, 5.38));
    const queueMix = ramp(progress, 5.4, 5.6);
    const story: Queue = { jobs: storyJobs(moment.own), now: storyClock(progress) };
    const poses = [
        ...lift(loopJobs(loop + HERO_START), loop + HERO_START, ramp(progress, HERO_LIFT, HERO_GONE)),
        ...clearView(pose(story.jobs, story.now), ramp(progress, 2.5, 2.85) * (1 - ramp(progress, 3.52, 3.6))),
        ...guestPoses(show, secondX, seconds),
        ...parcelPoses(drawer, secondX),
        ...lift(moment.queue.jobs, moment.queue.now, 1 - ramp(progress, 5.05, 5.65))
    ];
    const isPlaying = progress > QUEUE_MARKS;
    const storyUsage = usageOf(story);
    const doesGiantFit = fits(storyUsage, SHAPES.giant);
    const wish = isPlaying
        ? {
              shape: moment.own,
              usage: usageOf(moment.queue),
              doesFit: moment.canStart,
              show: ramp(progress, QUEUE_MARKS, 5.48),
              held: ramp(progress, 5.56, 5.66),
              isNamed: false
          }
        : {
              shape: SHAPES.giant,
              usage: storyUsage,
              doesFit: doesGiantFit,
              show: ramp(progress, 2.7, 2.92) * tellTurn(story.now, doesGiantFit),
              held: 0,
              isNamed: true
          };
    return {
        view: aim(
            { ...shot, azimuth: shot.azimuth + pointer[0] * 0.09, elevation: shot.elevation - pointer[1] * 0.05 },
            room,
            moment.aspect
        ),
        poses,
        machines,
        marks: drawMarks(poses, wish, night),
        drawer,
        night,
        fresh: mix(storyFresh(progress), moment.queueFresh, queueMix),
        ground: mixAll(DAY, NIGHT, night),
        seconds
    };
};

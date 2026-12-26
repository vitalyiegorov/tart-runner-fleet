import { aim, blendRooms, blendShots } from './camera';
import { mix, ramp } from './ease';
import { TRAY_REACH, TRAY_REST } from './frame';
import { isLive, poseJobs } from './job';
import { drawMarks } from './marks';
import { loopJobs, storyJobs } from './script';
import { SHAPES } from './shapes';
import { SCENES, SCENE_COUNT, SHOTS, storyClock, storyFresh } from './story-clock';

import type { Room, Shot } from './camera';
import type { Frame, Machine } from './frame';
import type { Vec3 } from './gl/matrix';
import type { Job, Pose } from './job';
import type { Measure } from './measure';
import type { Shape, Sheet } from './shapes';

export interface Moment {
    readonly progress: number;
    readonly seconds: number;
    readonly night: number;
    readonly pointer: readonly [number, number];
    readonly aspect: number;
    readonly measure: Measure;
    /** Jobs of the playable queue, on the clock `seconds`. */
    readonly queue: readonly Job[];
    readonly queueFresh: number;
    /** The size the reader is setting up. */
    readonly draft: Shape;
    /** The same size while it is still growing or shrinking to it. */
    readonly own: Shape;
}

const HERO_START = 5;
const SECOND = 17.4;
const FAR = 40;
const QUEUE_MARKS = 5.85;
const DAY: Vec3 = [0.8148, 0.8714, 0.8388];
const NIGHT: Vec3 = [0.003, 0.0075, 0.0075];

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

const guest = (shape: Job['shape'], from: number): Job => ({ shape, queued: from - 5, landed: from, ended: 1e6, deleted: 1e6 });
const GUESTS: readonly Job[] = [guest(SHAPES.large, 0), guest(SHAPES.small, 0), guest(SHAPES.medium, 0)];

const guestPoses = (show: number, x: number, seconds: number): readonly Pose[] =>
    show <= 0 ? [] : poseJobs(GUESTS, 100 + seconds).map(entry => Object.assign(entry, { x: entry.x + x }));

const parcel = (name: string): Sheet => ({ name, label: 'kept', stock: 'kraft' });
const MACHINE: Sheet = { name: 'your machine', label: '', stock: 'none' };
const LINUX: Sheet = { name: 'your Linux box', label: '', stock: 'none' };

/** What the drawer holds: plain parcels, sliding out with it. */
const parcelPoses = (drawer: number, x: number): readonly Pose[] =>
    drawer <= 0
        ? []
        : [
              { sheet: parcel('npm'), left: -2.65, height: 1.5 },
              { sheet: parcel('cache'), left: 0, height: 2.1 },
              { sheet: parcel('files'), left: 2.65, height: 1.2 }
          ].map(({ sheet, left, height }) => ({
              x: x + left,
              y: -0.8,
              z: TRAY_REST + 0.6 + drawer * TRAY_REACH,
              turn: 0,
              tilt: 0,
              width: 2.4,
              height: height * ramp(drawer, 0.6, 1),
              depth: 3,
              sheet,
              fold: 1,
              glow: 0,
              burn: 0
          }));

/** The first sheet folds up close, before the camera steps back to show what it covers. */
const FOLD: Shot = { target: [-1.2, 1.9, 1.2], width: 21.5, height: 17.5, azimuth: Math.PI / 4 + 0.04, elevation: 0.7 };

const shotAt = (progress: number, isTall: boolean, rooms: readonly Room[]): readonly [Shot, Room] => {
    const from = Math.min(Math.floor(progress), SCENE_COUNT - 1);
    const to = Math.min(from + 1, SCENE_COUNT - 1);
    const amount = ramp(progress - from, 0.22, 0.76);
    const near = SHOTS[SCENES[from] ?? 'hero'][isTall ? 'tall' : 'wide'];
    const far = SHOTS[SCENES[to] ?? 'hero'][isTall ? 'tall' : 'wide'];
    const open = { x: 0, y: 0, halfWidth: 1, halfHeight: 1 };
    const close = ramp(progress, 0.42, 0.6) * (1 - ramp(progress, 0.74, 0.95));
    return [blendShots(blendShots(near, far, amount), FOLD, close), blendRooms(rooms[from] ?? open, rooms[to] ?? open, amount)];
};

/** From above, a sheet over the mat would hide it, so the waiting ones hang beyond its far corner. */
const step = (poses: readonly Pose[], aside: number): readonly Pose[] => {
    poses.forEach(entry => {
        const wait = aside * ramp(entry.y, 2.4, 5);
        entry.x -= wait * 2;
        entry.z -= wait * 2.3;
        const size = 1 - wait * 0.26;
        entry.width *= size;
        entry.height *= size;
        entry.depth *= size;
    });
    return poses;
};

/** Everything the page shows at one scroll position and one moment, as plain data. */
export const compose = (moment: Moment): Frame => {
    const { progress, seconds, night, pointer, measure } = moment;
    const [shot, room] = shotAt(progress, measure.isTall, measure.rooms);
    const show = ramp(progress, 4.3, 4.85) * (1 - ramp(progress, 5.1, 5.4));
    const secondX = mix(FAR, SECOND, show);
    const machines: readonly Machine[] = [
        { origin: [0, 0, 0], graphite: 0, show: 1, name: MACHINE },
        ...(show > 0 ? [{ origin: [secondX, 0, 0] as const, graphite: 1, show, name: LINUX }] : [])
    ];
    const drawer = ramp(progress, 4.72, 5) * (1 - ramp(progress, 5.04, 5.28));
    const queueMix = ramp(progress, 5.4, 5.6);
    const clock = storyClock(progress);
    const poses = [
        ...lift(loopJobs(seconds + HERO_START), seconds + HERO_START, ramp(progress, 0.08, 0.7)),
        ...step(pose(storyJobs(moment.own), clock), ramp(progress, 2.5, 2.85) * (1 - ramp(progress, 3.1, 3.5))),
        ...guestPoses(show, secondX, seconds),
        ...parcelPoses(drawer, secondX),
        ...lift(moment.queue, seconds, 1 - ramp(progress, 5.4, 5.9))
    ];
    const isPlaying = progress > QUEUE_MARKS;
    const wish = isPlaying
        ? { shape: moment.draft, show: ramp(progress, QUEUE_MARKS, 5.97) }
        : { shape: SHAPES.giant, show: ramp(progress, 2.7, 2.92) * (1 - ramp(progress, 3.46, 3.56)) };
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
        ground: [mix(DAY[0], NIGHT[0], night), mix(DAY[1], NIGHT[1], night), mix(DAY[2], NIGHT[2], night)],
        seconds
    };
};

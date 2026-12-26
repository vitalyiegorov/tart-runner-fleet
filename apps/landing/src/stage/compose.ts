import { aim, blendRooms, blendShots } from './camera';
import { mix, ramp } from './ease';
import { isLive, poseJobs } from './job';
import { STORY, loopJobs } from './script';
import { SHAPES, SHAPE_LIST } from './shapes';
import { TRAY_REACH, TRAY_REST } from './stage';
import { SCENES, SCENE_COUNT, SHOTS, storyClock, storyFresh } from './story-clock';

import type { Room, Shot } from './camera';
import type { Vec3 } from './gl/matrix';
import type { Job, Pose } from './job';
import type { Measure } from './measure';
import type { Frame, Machine } from './stage';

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
}

const HERO_START = 5;
const SECOND = 17.4;
const FAR = 40;
const DAY: Vec3 = [0.8963, 0.9387, 0.9131];
const NIGHT: Vec3 = [0.003, 0.0075, 0.0075];

const pose = (jobs: readonly Job[], now: number): readonly Pose[] => {
    const live = jobs.filter(job => isLive(job, now));
    return live.length === 0 ? [] : poseJobs(live, now);
};

/** The opening lanterns let go of the mat and float out of the picture. */
const heroPoses = (seconds: number, progress: number): readonly Pose[] => {
    const gone = ramp(progress, 0.1, 0.95);
    if (gone >= 1) {
        return [];
    }
    const poses = pose(loopJobs(seconds + HERO_START), seconds + HERO_START);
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

const PARCEL = SHAPE_LIST.length;

/** What the drawer holds: plain parcels, sliding out with it. */
const parcelPoses = (drawer: number, x: number): readonly Pose[] =>
    drawer <= 0
        ? []
        : [
              { x: -1.35, z: 1.9, size: 2.1, height: 1.15 },
              { x: 1.15, z: 1.6, size: 1.7, height: 0.8 },
              { x: 0.95, z: -0.6, size: 2, height: 1.4 }
          ].map(({ x: left, z, size, height }) => ({
              x: x + left,
              y: -0.8,
              z: TRAY_REST + z + drawer * TRAY_REACH,
              turn: 0,
              tilt: 0,
              width: size,
              height: height * ramp(drawer, 0.25, 0.75),
              depth: size,
              print: PARCEL,
              fold: 1,
              glow: 0,
              burn: 0
          }));

const shotAt = (progress: number, isTall: boolean, rooms: readonly Room[]): readonly [Shot, Room] => {
    const from = Math.min(Math.floor(progress), SCENE_COUNT - 1);
    const to = Math.min(from + 1, SCENE_COUNT - 1);
    const amount = ramp(progress - from, 0.22, 0.76);
    const near = SHOTS[SCENES[from] ?? 'hero'][isTall ? 'tall' : 'wide'];
    const far = SHOTS[SCENES[to] ?? 'hero'][isTall ? 'tall' : 'wide'];
    const open = { x: 0, y: 0, halfWidth: 1, halfHeight: 1 };
    return [blendShots(near, far, amount), blendRooms(rooms[from] ?? open, rooms[to] ?? open, amount)];
};

/** Everything the page shows at one scroll position and one moment, as plain data. */
export const compose = (moment: Moment): Frame => {
    const { progress, seconds, night, pointer, measure } = moment;
    const [shot, room] = shotAt(progress, measure.isTall, measure.rooms);
    const show = ramp(progress, 4.3, 4.85) * (1 - ramp(progress, 5.2, 5.75));
    const secondX = mix(FAR, SECOND, show);
    const machines: readonly Machine[] = [
        { origin: [0, 0, 0], graphite: 0, show: 1 },
        ...(show > 0 ? [{ origin: [secondX, 0, 0] as const, graphite: 1, show }] : [])
    ];
    const drawer = ramp(progress, 4.72, 5) * (1 - ramp(progress, 5.12, 5.4));
    const queueMix = ramp(progress, 5.4, 5.6);
    const clock = storyClock(progress);
    return {
        view: aim(
            { ...shot, azimuth: shot.azimuth + pointer[0] * 0.09, elevation: shot.elevation - pointer[1] * 0.05 },
            room,
            moment.aspect
        ),
        poses: [
            ...heroPoses(seconds, progress),
            ...pose(STORY, clock),
            ...guestPoses(show, secondX, seconds),
            ...parcelPoses(drawer, secondX),
            ...pose(moment.queue, seconds)
        ],
        machines,
        drawer,
        night,
        fresh: mix(storyFresh(progress), moment.queueFresh, queueMix),
        ground: [mix(DAY[0], NIGHT[0], night), mix(DAY[1], NIGHT[1], night), mix(DAY[2], NIGHT[2], night)],
        seconds
    };
};

import { aim } from './camera';
import { mix } from './ease';
import { isLive, poseJobs } from './job';

import type { Shot, View } from './camera';
import type { Frame } from './frame';
import type { Vec3 } from './gl/matrix';
import type { Job, Pose } from './job';
import type { Shape, Sheet } from './shapes';

/** The last scene: the reader's own machine at work on the empty mat, made again for every job. */
export interface Encore {
    /** Seconds since the reader arrived here. */
    readonly seconds: number;
    readonly night: number;
    readonly pointer: readonly [number, number];
    readonly aspect: number;
    readonly own: Shape;
    readonly isTall: boolean;
    /** Of the picture, in pixels. */
    readonly height: number;
}

const ROUND = 10;
/** The header above the picture and the last row of the page below it, in pixels. */
const HEADER = 72;
const FOOTER = 104;
const MACHINE: Sheet = { name: 'your machine', label: '', stock: 'none' };
/* The two colours of the closing section, `--closing` in globals.css, in linear light. */
const DAY: Vec3 = [0.0844, 0.6724, 0.4508];
const NIGHT: Vec3 = [0, 0.0843, 0.0497];

const WIDE: Shot = { target: [0, 1.1, 0], width: 20.5, height: 18.5, azimuth: Math.PI / 4 - 0.12, elevation: 0.72 };
const TALL: Shot = { ...WIDE, target: [0, 0.2, 0], width: 21.5, height: 22 };

const posesAt = ({ own, seconds, isTall }: Encore): readonly Pose[] => {
    const fall = isTall ? 0.6 : 0.78;
    const round = Math.floor(seconds / ROUND);
    const jobs = [round - 1, round].map((turn): Job => {
        const start = turn * ROUND;
        return { shape: own, queued: start, landed: start + 2.7, ended: start + 7, deleted: start + 7.4 };
    });
    const live = jobs.filter(job => job.queued >= 0 && isLive(job, seconds));
    /* The sheet comes in lower than in the story, under the header. */
    return live.flatMap(job => poseJobs([job], seconds).map(entry => Object.assign(entry, { y: entry.y * fall })));
};

const viewOf = ({ aspect, isTall, pointer, height }: Encore): View => {
    const shot = isTall ? TALL : WIDE;
    const room = isTall
        ? { x: 0, y: 0, halfWidth: 1, halfHeight: 1 }
        : { x: 0.45, y: (FOOTER - HEADER) / height, halfWidth: 0.53, halfHeight: 0.96 * (1 - (HEADER + FOOTER) / height) };
    return aim({ ...shot, azimuth: shot.azimuth + pointer[0] * 0.09, elevation: shot.elevation - pointer[1] * 0.05 }, room, aspect);
};

export const composeEncore = (encore: Encore): Frame => ({
    view: viewOf(encore),
    poses: posesAt(encore),
    machines: [{ origin: [0, 0, 0], graphite: 0, show: 1, name: MACHINE }],
    marks: [],
    drawer: 0,
    night: encore.night * 0.7,
    fresh: 1,
    ground: [mix(DAY[0], NIGHT[0], encore.night), mix(DAY[1], NIGHT[1], encore.night), mix(DAY[2], NIGHT[2], encore.night)],
    seconds: encore.seconds
});

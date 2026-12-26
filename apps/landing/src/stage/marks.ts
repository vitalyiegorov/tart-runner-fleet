import { clamp, mix, ramp } from './ease';
import { GIB_PER_UNIT, HOST, freeSheet } from './shapes';

import type { Mark } from './frame';
import type { Pose } from './job';
import type { Shape, Sheet } from './shapes';

const EDGE = HOST.cpu / 2;
const LANDING = 2.4;
const INK: Tone = [0.24, 0.1, 0.01];

type Tone = readonly [number, number, number];
const CHALK: Tone = [0.86, 0.96, 0.91];
const MINT: Tone = [0.4, 0.95, 0.78];
const AMBER_DAY: Tone = [0.93, 0.5, 0.08];
const AMBER_NIGHT: Tone = [1, 0.68, 0.3];

interface Room {
    readonly cpu: number;
    readonly units: number;
}

const standingOn = (poses: readonly Pose[]) => poses.filter(pose => Math.abs(pose.x) < EDGE && Math.abs(pose.z) < EDGE);

/** The room left on the first machine. A box counts as it comes down, so the edge glides. */
const roomLeft = (poses: readonly Pose[]): Room => {
    const standing = standingOn(poses);
    const sum = (read: (pose: Pose) => number) =>
        standing.reduce((total, pose) => total + read(pose) * pose.fold * clamp(1 - pose.y / LANDING) * (1 - ramp(pose.burn, 0.5, 1)), 0);
    return { cpu: HOST.cpu - sum(pose => pose.width), units: HOST.memory / GIB_PER_UNIT - sum(pose => pose.depth) };
};

/** How much a box is still in the air over the first machine. The count is only printed once it stands. */
const airborne = (poses: readonly Pose[]): number =>
    standingOn(poses).reduce((most, pose) => Math.max(most, ramp(pose.y, 0, 0.3) * (1 - ramp(pose.y, 2.8, 4.5))), 0);

export interface Wish {
    readonly shape: Shape;
    readonly show: number;
}

const wishSheet = ({ name }: Shape, doesFit: boolean): Sheet => ({ name, label: doesFit ? 'fits' : 'waits', stock: 'none' });

/** Draws the free rectangle, and over it the footprint of the job that wants to stand there. */
export const drawMarks = (poses: readonly Pose[], { shape, show }: Wish, night: number): readonly Mark[] => {
    if (show <= 0) {
        return [];
    }
    const room = roomLeft(poses);
    const corner = { x: EDGE - room.cpu, z: room.units - EDGE };
    /* The number changes once per job, when its box is half way down. */
    const settled = standingOn(poses).filter(pose => pose.y < LANDING / 2 && pose.fold > 0.5 && pose.burn < 0.75);
    const cpu = settled.reduce<number>((left, pose) => left - pose.width, HOST.cpu);
    const units = settled.reduce<number>((left, pose) => left - pose.depth, HOST.memory / GIB_PER_UNIT);
    const depth = shape.memory / GIB_PER_UNIT;
    const doesFit = shape.cpu <= room.cpu + 0.1 && depth <= room.units + 0.1;
    const amber = [
        mix(AMBER_DAY[0], AMBER_NIGHT[0], night),
        mix(AMBER_DAY[1], AMBER_NIGHT[1], night),
        mix(AMBER_DAY[2], AMBER_NIGHT[2], night)
    ] as const;
    const ink = 1 - airborne(poses);
    const shared = { ...corner, ink, free: [room.cpu, room.units] as const };
    const free: Mark = {
        ...shared,
        isFree: true,
        width: room.cpu,
        depth: room.units,
        tone: [...CHALK, show * ink],
        letter: CHALK,
        /* One number at a time: a job that fits is named instead of the room it goes to. */
        sheet: doesFit ? null : freeSheet(Math.round(cpu), Math.round(units * GIB_PER_UNIT))
    };
    const wish: Mark = {
        ...shared,
        isFree: false,
        width: shape.cpu,
        depth,
        tone: [...(doesFit ? MINT : amber), show * ink],
        letter: doesFit ? CHALK : [mix(INK[0], amber[0], night), mix(INK[1], amber[1], night), mix(INK[2], amber[2], night)],
        sheet: wishSheet(shape, doesFit)
    };
    return cpu > 0.5 && units > 0.5 ? [free, wish] : [];
};

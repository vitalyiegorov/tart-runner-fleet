import { clamp, mix, ramp } from './ease';
import { GIB_PER_UNIT, HOST } from './shapes';

import type { Pose } from './job';
import type { Shape } from './shapes';
import type { Mark } from './stage';

const EDGE = HOST.cpu / 2;
const LANDING = 2.4;

type Tone = readonly [number, number, number];
const CHALK: Tone = [0.86, 0.96, 0.91];
const MINT: Tone = [0.4, 0.95, 0.78];
const AMBER_DAY: Tone = [0.93, 0.5, 0.08];
const AMBER_NIGHT: Tone = [1, 0.68, 0.3];

interface Room {
    readonly cpu: number;
    readonly units: number;
}

/** The room left on the first machine. A box counts as it comes down, so the edge glides. */
const roomLeft = (poses: readonly Pose[]): Room => {
    const standing = poses.filter(pose => Math.abs(pose.x) < EDGE && Math.abs(pose.z) < EDGE);
    const sum = (read: (pose: Pose) => number) =>
        standing.reduce((total, pose) => total + read(pose) * pose.fold * clamp(1 - pose.y / LANDING) * (1 - ramp(pose.burn, 0.5, 1)), 0);
    return { cpu: HOST.cpu - sum(pose => pose.width), units: HOST.memory / GIB_PER_UNIT - sum(pose => pose.depth) };
};

export interface Wish {
    readonly shape: Shape;
    readonly show: number;
}

/** Draws the free rectangle, and over it the footprint of the job that wants to stand there. */
export const drawMarks = (poses: readonly Pose[], { shape, show }: Wish, night: number): readonly Mark[] => {
    if (show <= 0) {
        return [];
    }
    const room = roomLeft(poses);
    const corner = { x: EDGE - room.cpu, z: room.units - EDGE };
    const cpu = Math.round(room.cpu);
    const units = Math.round(room.units);
    const depth = shape.memory / GIB_PER_UNIT;
    const doesFit = shape.cpu <= room.cpu + 0.1 && depth <= room.units + 0.1;
    const amber = [
        mix(AMBER_DAY[0], AMBER_NIGHT[0], night),
        mix(AMBER_DAY[1], AMBER_NIGHT[1], night),
        mix(AMBER_DAY[2], AMBER_NIGHT[2], night)
    ] as const;
    const free: Mark = {
        ...corner,
        width: room.cpu,
        depth: room.units,
        tone: [...CHALK, show],
        sheet: { name: `${cpu}×${units * GIB_PER_UNIT}`, label: 'free', stock: 'none' }
    };
    const wish: Mark = { ...corner, width: shape.cpu, depth, tone: [...(doesFit ? MINT : amber), show], sheet: null };
    return cpu > 0 && units > 0 ? [free, wish] : [wish];
};

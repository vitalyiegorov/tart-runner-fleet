import { mix, ramp } from './ease';
import { GIB_PER_UNIT, HOST, freeSheet } from './shapes';

import type { Mark } from './frame';
import type { Pose } from './job';
import type { Usage } from './scheduler';
import type { Shape, Sheet } from './shapes';

const EDGE = HOST.cpu / 2;
const INK: Tone = [0.24, 0.1, 0.01];

type Tone = readonly [number, number, number];
const CHALK: Tone = [0.86, 0.96, 0.91];
/** On a mint patch, chalk would be lost. */
const PINE: Tone = [0.02, 0.12, 0.1];
const MINT: Tone = [0.4, 0.95, 0.78];
const AMBER_DAY: Tone = [0.93, 0.5, 0.08];
const AMBER_NIGHT: Tone = [1, 0.68, 0.3];

interface Room {
    readonly cpu: number;
    readonly units: number;
}

/** The room admission still has to give. It counts a job from its call, before its box has landed. */
const roomLeft = (poses: readonly Pose[]): Room => ({
    cpu: poses.reduce<number>((left, { takes }) => left - takes[0], HOST.cpu),
    units: poses.reduce<number>((left, { takes }) => left - takes[1], HOST.memory / GIB_PER_UNIT)
});

interface Wish {
    readonly shape: Shape;
    readonly show: number;
    /** What admission counts as taken. The room drawn on the mat only glides toward it. */
    readonly usage: Usage;
    /** Admission's own answer, which also knows the free slots and the host's signal. */
    readonly doesFit: boolean;
    /** Whether the picture also names the room that is taken. */
    readonly isNamed: boolean;
    /** How clearly the places of boxes still on their way are drawn. */
    readonly held: number;
}

const wishSheet = ({ name }: Shape, doesFit: boolean): Sheet => ({ name, label: doesFit ? 'fits' : 'waits', stock: 'none' });

/** The places already promised to boxes that are still in the air. */
const promised = (poses: readonly Pose[], held: number): readonly Mark[] =>
    poses.flatMap((pose, index): readonly Mark[] => {
        const [width, depth] = pose.takes;
        const show = held * ramp(pose.y, 0, 0.6) * (pose.burn > 0 ? 0 : 1);
        if (width < 0.5 || show <= 0) {
            return [];
        }
        const before = roomLeft(poses.slice(0, index));
        return [
            {
                x: EDGE - before.cpu,
                z: before.units - EDGE,
                width,
                depth,
                edge: 'dashed',
                tone: [...MINT, show],
                letter: CHALK,
                sheet: { name: pose.sheet.name, label: 'admitted', stock: 'none' },
                ink: ramp(width / pose.width, 0.9, 1),
                free: [width, depth]
            }
        ];
    });

/** Says of the empty mat above the boxes why nothing can stand there: their cores are in use. */
const spentMark = (room: Room, show: number): readonly Mark[] => {
    const [width, depth] = [HOST.cpu - room.cpu, room.units];
    return width < 4 || depth < 3
        ? []
        : [
              {
                  x: -EDGE,
                  z: room.units - EDGE,
                  width,
                  depth,
                  edge: 'bare',
                  tone: [...CHALK, show * 0.8],
                  letter: CHALK,
                  sheet: { name: 'taken', label: 'cores in use', stock: 'none' },
                  ink: 1,
                  free: [width, depth]
              }
          ];
};

/** Draws the free rectangle, and over it the footprint of the job that wants to stand there. */
export const drawMarks = (all: readonly Pose[], { shape, show, usage, doesFit, held, isNamed }: Wish, night: number): readonly Mark[] => {
    const poses = all.filter(pose => pose.x < EDGE);
    const places = promised(poses, held);
    const room = roomLeft(poses);
    if (show <= 0 || room.cpu < 0.5 || room.units < 0.5) {
        return places;
    }
    const depth = shape.memory / GIB_PER_UNIT;
    const amber = [
        mix(AMBER_DAY[0], AMBER_NIGHT[0], night),
        mix(AMBER_DAY[1], AMBER_NIGHT[1], night),
        mix(AMBER_DAY[2], AMBER_NIGHT[2], night)
    ] as const;
    /* While the free room changes size its number would race, so both step back until it rests. */
    const gliding = Math.abs(room.cpu - Math.round(room.cpu)) + Math.abs(room.units - Math.round(room.units));
    const ink = 1 - ramp(gliding, 0, 0.3);
    const shared = { x: EDGE - room.cpu, z: room.units - EDGE, ink, free: [room.cpu, room.units] as const };
    const free: Mark = {
        ...shared,
        edge: 'dashed',
        width: room.cpu,
        depth: room.units,
        tone: [...CHALK, show],
        letter: CHALK,
        /* One number at a time: a job that fits is named instead of the room it goes to. */
        sheet: doesFit ? null : freeSheet(HOST.cpu - usage.cpu, HOST.memory - usage.memory)
    };
    const wish: Mark = {
        ...shared,
        edge: 'filled',
        width: shape.cpu,
        depth,
        tone: [...(doesFit ? MINT : amber), show],
        letter: doesFit ? PINE : [mix(INK[0], amber[0], night), mix(INK[1], amber[1], night), mix(INK[2], amber[2], night)],
        sheet: wishSheet(shape, doesFit)
    };
    return [free, wish, ...places, ...(isNamed ? spentMark(room, show * ink) : [])];
};

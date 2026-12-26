import type { View } from './camera';
import type { Vec3 } from './gl/matrix';
import type { Pose } from './job';
import type { Sheet } from './shapes';

/** The cache drawer: where its middle rests under the second machine, and how far it slides out. */
export const TRAY_REST = 3.9;
export const TRAY_REACH = 6.5;

export interface Machine {
    readonly origin: Vec3;
    readonly graphite: number;
    readonly show: number;
    /** What its owner calls it, cut into the side. */
    readonly name: Sheet;
}

/** A footprint drawn on the mat, its near left corner at `x`, `z`. */
export interface Mark {
    readonly x: number;
    readonly z: number;
    readonly width: number;
    readonly depth: number;
    readonly tone: readonly [number, number, number, number];
    /** Room is dashed, free or spoken for; a job that asks for room is filled; a bare mark is only its words. */
    readonly edge: 'filled' | 'dashed' | 'bare';
    readonly sheet: Sheet | null;
    readonly letter: Vec3;
    /** How clearly the sheet is printed. */
    readonly ink: number;
    /** The free room it is measured against. */
    readonly free: readonly [number, number];
}

export interface Frame {
    readonly view: View;
    readonly poses: readonly Pose[];
    readonly machines: readonly Machine[];
    readonly marks: readonly Mark[];
    /** How far the cache drawer of the second machine is pulled out, 0 to 1. */
    readonly drawer: number;
    readonly night: number;
    readonly fresh: number;
    readonly ground: Vec3;
    readonly seconds: number;
}

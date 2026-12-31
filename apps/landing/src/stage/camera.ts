import { mix, mixAll } from './ease';
import { lookAt, multiply, perspective } from './gl/matrix';

import type { Vec3 } from './gl/matrix';

/** The part of the window the words leave free, in clip units. */
export interface Room {
    readonly x: number;
    readonly y: number;
    readonly halfWidth: number;
    readonly halfHeight: number;
}

/** What a scene looks at: a target, how much of the world must fit, and from where. */
export interface Shot {
    readonly target: Vec3;
    readonly width: number;
    readonly height: number;
    readonly azimuth: number;
    readonly elevation: number;
    /** How far above the middle of its room the target stands, in the units of the world. */
    readonly rise: number;
}

export interface View {
    readonly matrix: Float32Array;
    readonly eye: Vec3;
}

const HALF = Math.tan((11 * Math.PI) / 180);
/** How the printed scenes were taken; see `docs/BRAND.md`. */
export const PRINT = { aspect: 4 / 3, margin: 1.28 } as const;

export const blendShots = (from: Shot, to: Shot, amount: number): Shot => ({
    target: mixAll(from.target, to.target, amount),
    width: mix(from.width, to.width, amount),
    height: mix(from.height, to.height, amount),
    azimuth: mix(from.azimuth, to.azimuth, amount),
    elevation: mix(from.elevation, to.elevation, amount),
    rise: mix(from.rise, to.rise, amount)
});

export const blendRooms = (from: Room, to: Room, amount: number): Room => ({
    x: mix(from.x, to.x, amount),
    y: mix(from.y, to.y, amount),
    halfWidth: mix(from.halfWidth, to.halfWidth, amount),
    halfHeight: mix(from.halfHeight, to.halfHeight, amount)
});

/**
 * Aims the camera so the shot fits the room, whatever the window's shape. The lens does the fitting: the camera stands
 * where the print was taken from, or the live picture would show another perspective than the print it takes over from.
 */
export const aim = (shot: Shot, room: Room, aspect: number): View => {
    const distance = (PRINT.margin * Math.max(shot.height, shot.width / PRINT.aspect)) / (2 * HALF);
    const half = Math.max(shot.height / room.halfHeight, shot.width / (aspect * room.halfWidth)) / (2 * distance);
    const { target, azimuth, elevation } = shot;
    const flat = Math.cos(elevation) * distance;
    const eye: Vec3 = [
        target[0] + Math.sin(azimuth) * flat,
        target[1] + Math.sin(elevation) * distance,
        target[2] + Math.cos(azimuth) * flat
    ];
    const lens = perspective({
        half,
        aspect,
        shiftX: room.x,
        shiftY: room.y + shot.rise / (distance * half),
        near: Math.max(distance - 45, 0.5),
        far: distance + 160
    });
    return { matrix: multiply(lens, lookAt(eye, target)), eye };
};

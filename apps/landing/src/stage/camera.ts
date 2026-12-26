import { mix } from './ease';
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
}

export interface View {
    readonly matrix: Float32Array;
    readonly eye: Vec3;
}

const HALF = Math.tan((11 * Math.PI) / 180);

export const blendShots = (from: Shot, to: Shot, amount: number): Shot => ({
    target: [
        mix(from.target[0], to.target[0], amount),
        mix(from.target[1], to.target[1], amount),
        mix(from.target[2], to.target[2], amount)
    ],
    width: mix(from.width, to.width, amount),
    height: mix(from.height, to.height, amount),
    azimuth: mix(from.azimuth, to.azimuth, amount),
    elevation: mix(from.elevation, to.elevation, amount)
});

export const blendRooms = (from: Room, to: Room, amount: number): Room => ({
    x: mix(from.x, to.x, amount),
    y: mix(from.y, to.y, amount),
    halfWidth: mix(from.halfWidth, to.halfWidth, amount),
    halfHeight: mix(from.halfHeight, to.halfHeight, amount)
});

/** Aims the camera so the shot fits the room, whatever the window's shape. */
export const aim = (shot: Shot, room: Room, aspect: number): View => {
    const distance = Math.max(shot.height / (2 * HALF * room.halfHeight), shot.width / (2 * HALF * aspect * room.halfWidth));
    const { target, azimuth, elevation } = shot;
    const flat = Math.cos(elevation) * distance;
    const eye: Vec3 = [
        target[0] + Math.sin(azimuth) * flat,
        target[1] + Math.sin(elevation) * distance,
        target[2] + Math.cos(azimuth) * flat
    ];
    const lens = perspective({
        half: HALF,
        aspect,
        shiftX: room.x,
        shiftY: room.y,
        near: Math.max(distance - 45, 0.5),
        far: distance + 160
    });
    return { matrix: multiply(lens, lookAt(eye, target)), eye };
};

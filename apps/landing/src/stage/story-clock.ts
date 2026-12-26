import { mix, ramp } from './ease';

import type { Shot } from './camera';

/** The scenes in page order. The number is the scroll position at which each one rests. */
export const SCENES = ['hero', 'label', 'throwaway', 'turn', 'signal', 'keep', 'queue'] as const;
export type SceneName = (typeof SCENES)[number];

/** Scroll position to story seconds. Between two rows the clock runs evenly. */
const CLOCK: readonly (readonly [number, number])[] = [
    [0, 5.6],
    [0.3, 6.2],
    [1, 10.72],
    [1.22, 11.2],
    [1.42, 12.6],
    [1.72, 20],
    [2, 20.98],
    [2.3, 22.9],
    [2.5, 24.2],
    [3, 29.5],
    [3.2, 31],
    [3.62, 40],
    [4, 45],
    [4.4, 48.8],
    [4.75, 53],
    [5, 55],
    [5.3, 58],
    [5.72, 64]
];

export const storyClock = (progress: number): number => {
    const next = CLOCK.findIndex(([at]) => at > progress);
    if (next <= 0) {
        return next === 0 ? (CLOCK[0]?.[1] ?? 0) : (CLOCK.at(-1)?.[1] ?? 0);
    }
    const [fromAt, from] = CLOCK[next - 1] ?? [0, 0];
    const [toAt, to] = CLOCK[next] ?? [1, 0];
    return mix(from, to, (progress - fromAt) / (toAt - fromAt));
};

/** Story seconds at which each step of the runner's life happens, from plan to delete. */
const STEPS = [6.4, 10, 11.2, 12, 12.6, 18.6, 19.4, 20, 20.35];

export const storyStep = (progress: number): number => {
    const clock = storyClock(progress);
    return STEPS.findLastIndex(at => at <= clock);
};

/** 1 while the host still reports; it goes quiet in the fourth scene. */
export const storyFresh = (progress: number): number => 1 - ramp(progress, 3.62, 3.82) + ramp(progress, 4.25, 4.42);

const ISO = Math.PI / 4;

interface SceneShots {
    readonly wide: Shot;
    readonly tall: Shot;
}

const shot = (target: Shot['target'], size: readonly [number, number], angle: readonly [number, number]): Shot => ({
    target,
    width: size[0],
    height: size[1],
    azimuth: ISO + angle[0],
    elevation: angle[1]
});

export const SHOTS: Readonly<Record<SceneName, SceneShots>> = {
    hero: { wide: shot([0.3, 0.4, 0], [21.5, 15], [-0.1, 0.56]), tall: shot([0, 0, 0], [19.8, 17], [0, 0.6]) },
    label: { wide: shot([0.4, 2.2, 0.4], [21.5, 17], [0.12, 0.7]), tall: shot([-1.4, 1.6, 1.4], [17.5, 16], [0.08, 0.74]) },
    throwaway: { wide: shot([0.5, 0.8, 0.5], [20.5, 13], [-0.12, 0.46]), tall: shot([-0.6, 0.6, 0.6], [18.6, 14.5], [-0.04, 0.5]) },
    turn: { wide: shot([-0.6, 3.2, -0.6], [21.5, 19], [0.06, 0.5]), tall: shot([-0.4, 2.8, -0.4], [20.5, 20], [0, 0.52]) },
    signal: { wide: shot([0, 2, 0], [21, 17], [-0.16, 0.5]), tall: shot([0, 2.2, 0], [20, 19], [-0.06, 0.52]) },
    keep: { wide: shot([9.6, -1, 2.2], [40, 23], [-0.12, 0.6]), tall: shot([10.5, -1, 1.6], [36, 24], [-0.3, 0.72]) },
    queue: { wide: shot([-0.2, 2.9, -0.2], [21.5, 19], [0, 0.56]), tall: shot([-0.2, 2.2, -0.2], [20, 20], [0, 0.6]) }
};

export const SCENE_COUNT = SCENES.length;

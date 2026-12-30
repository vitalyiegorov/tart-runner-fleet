import { mix, ramp } from './ease';

import type { Shot } from './camera';

/** The scenes in page order. The number is the scroll position at which each one rests. */
export const SCENES = ['hero', 'label', 'throwaway', 'turn', 'signal', 'keep', 'queue'] as const;
export type SceneName = (typeof SCENES)[number];

/** Scroll position to story seconds. Between two rows the clock runs evenly. */
const CLOCK: readonly (readonly [number, number])[] = [
    [0, 5.6],
    [0.3, 6.2],
    [0.42, 9.6],
    [0.55, 10.55],
    [0.76, 11.1],
    [0.9, 12.05],
    [1, 12.7],
    [1.3, 13.2],
    [1.7, 20],
    [2, 20.98],
    [2.3, 22.2],
    [2.46, 22.4],
    [2.9, 28.9],
    [3, 29.5],
    [3.04, 30.6],
    [3.17, 35.6],
    [3.36, 38.2],
    [3.5, 41],
    [3.62, 42],
    [4, 45],
    [4.4, 48.8],
    [4.72, 53.6],
    [5, 55],
    [5.3, 58],
    [5.72, 64]
];

/** The rows on either side of a scroll position. Past the end, twice the last one. */
const rowsAt = (progress: number) => {
    const next = CLOCK.findIndex(([at]) => at > progress);
    const to = CLOCK.at(next) ?? [1, 0];
    return { from: CLOCK[next - 1] ?? to, to };
};

export const storyClock = (progress: number): number => {
    const { from, to } = rowsAt(progress);
    return from === to ? to[1] : mix(from[1], to[1], (progress - from[0]) / (to[0] - from[0]));
};

/** How much happens around a scroll position, in story seconds for one scene. */
export const storyDensity = (progress: number): number => {
    const { from, to } = rowsAt(progress);
    return from === to ? 0 : (to[1] - from[1]) / (to[0] - from[0]);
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
    hero: { wide: shot([0.3, 0.4, 0], [21.5, 16], [-0.1, 0.56]), tall: shot([0, 0, 0], [21.6, 18], [0, 0.6]) },
    label: { wide: shot([0, 0.9, 0], [21.5, 21], [0.1, 1.02]), tall: shot([0, 0.9, 0], [21, 20.6], [0.06, 1]) },
    throwaway: { wide: shot([-0.4, 1, 0.4], [20.6, 17], [-0.16, 0.44]), tall: shot([-0.2, 0.9, 0.2], [20.6, 14.5], [-0.06, 0.48]) },
    /* From above, with the rulers square to the page: this scene is about the sums. */
    turn: { wide: shot([1, 0, -1.7], [21.5, 20.6], [-ISO, 1.36]), tall: shot([1, 0, -1.7], [21, 20], [-ISO, 1.36]) },
    signal: { wide: shot([0, 2, 0], [21, 20.5], [-0.16, 0.5]), tall: shot([0, 2.2, 0], [21.6, 20], [-0.06, 0.52]) },
    keep: { wide: shot([12.8, -1, 4.2], [35, 26], [-0.1, 0.66]), tall: shot([17.6, -1, 3.4], [21.5, 25], [-0.5, 0.86]) },
    queue: { wide: shot([1.4, 2.3, -1.4], [24.5, 21.5], [0, 0.6]), tall: shot([0.7, 1.2, -0.7], [25, 15.5], [0, 0.72]) }
};

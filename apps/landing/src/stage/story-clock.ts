import { mix, ramp } from './ease';

import type { Shot } from './camera';

/** The scenes in page order. The number is the scroll position at which each one rests. */
export const SCENES = ['hero', 'label', 'throwaway', 'turn', 'signal', 'keep', 'queue'] as const;
export type SceneName = (typeof SCENES)[number];

/** Scroll position to story seconds. Between two rows the clock runs evenly. */
const CLOCK: readonly (readonly [number, number])[] = [
    [0, 5.6],
    [0.3, 6.2],
    [0.38, 9],
    [0.45, 9.95],
    [0.55, 10.55],
    [0.76, 11.1],
    [0.9, 12.05],
    [1, 12.7],
    [1.3, 13.2],
    [1.7, 20],
    [2, 20.98],
    [2.15, 21.45],
    [2.46, 22.4],
    [2.9, 28.9],
    [3, 29.5],
    [3.035, 31.4],
    [3.18, 32.6],
    [3.2, 34.1],
    [3.325, 38.2],
    [3.37, 38.85],
    [3.49, 40.2],
    [3.54, 41.1],
    [3.61, 42],
    [4, 45],
    [4.3, 48.95],
    [4.4, 50.05],
    [4.46, 51],
    [4.72, 53.6],
    [5, 55],
    [5.3, 58.4],
    [5.4, 61.5],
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
export const storyFresh = (progress: number): number => 1 - ramp(progress, 3.65, 3.81) + ramp(progress, 4.2, 4.3);

const ISO = Math.PI / 4;

interface SceneShots {
    readonly wide: Shot;
    readonly tall: Shot;
}

const shot = (target: Shot['target'], size: readonly [number, number], angle: readonly [number, number, number?]): Shot => ({
    target,
    width: size[0],
    height: size[1],
    azimuth: ISO + angle[0],
    elevation: angle[1],
    rise: angle[2] ?? 0
});

/* The prints were taken in the wide shots. A tall one looks from the same side, so that it can take over from a print. */
export const SHOTS: Readonly<Record<SceneName, SceneShots>> = {
    hero: { wide: shot([0.3, 0.4, 0], [21.5, 16], [-0.1, 0.56]), tall: shot([0.3, 0.4, 0], [21, 17], [-0.1, 0.56, 0.8]) },
    label: { wide: shot([0, 0.9, 0], [21.5, 21], [0.1, 1.02]), tall: shot([0, 0.9, 0], [21, 20.6], [0.1, 1.02]) },
    throwaway: { wide: shot([-0.4, 1, 0.4], [20.6, 17], [-0.16, 0.44]), tall: shot([-0.4, 1, 0.4], [21.8, 14.5], [-0.16, 0.44]) },
    /* From above, with the rulers square to the page: this scene is about the sums. */
    turn: { wide: shot([1, 0, -1.7], [21.5, 20.6], [-ISO, 1.36]), tall: shot([1, 0, -1.7], [21, 20], [-ISO, 1.36]) },
    signal: { wide: shot([0, 2, 0], [21, 20.5], [-0.16, 0.5]), tall: shot([0, 2, 0], [22.8, 20], [-0.16, 0.5]) },
    keep: { wide: shot([12.8, -1, 4.2], [35, 26], [-0.1, 0.66]), tall: shot([17.6, -1, 3.4], [21.5, 25], [-0.5, 0.86]) },
    queue: { wide: shot([1.4, 2.3, -1.4], [24.5, 21.5], [0, 0.6]), tall: shot([0.7, 1.2, -0.7], [25, 15.5], [0, 0.72, 0.75]) }
};

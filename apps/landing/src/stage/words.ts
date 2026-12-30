import type { Travel } from './pace';

interface Change {
    readonly leave: number;
    readonly come: number;
}

/**
 * Which words stand beside the picture: those of the scene the reader is going to, as soon as the picture shows it, or at
 * once for a reader who skips a scene. The words before them go when the picture leaves their scene.
 *
 * For each way between two scenes, first going on and then coming back: where the old words leave, and where the new scene
 * can be recognised. The picture takes about four tenths of a second from one to the other.
 */
const CHANGES: readonly (readonly [Change, Change])[] = [
    [
        { leave: 0.12, come: 0.3 },
        { leave: 0.44, come: 0.34 }
    ],
    [
        { leave: 1.12, come: 1.33 },
        { leave: 1.77, come: 1.62 }
    ],
    [
        { leave: 2.34, come: 2.49 },
        { leave: 2.6, come: 2.51 }
    ],
    /* Going on, the big job first gets its turn: "fits" has lit up, and its paper begins to fold. */
    [
        { leave: 3.42, come: 3.55 },
        { leave: 3.76, come: 3.6 }
    ],
    [
        { leave: 4.32, come: 4.43 },
        { leave: 4.6, come: 4.5 }
    ],
    [
        { leave: 5.2, come: 5.35 },
        { leave: 5.58, come: 5.47 }
    ]
];
/** A page slower than this, in scenes a second, has nearly got where its reader wants it. Before, the next swipe may follow. */
const CALM = 1;

export interface Words {
    /** The scene the reader is going to, or is in. */
    readonly scene: number;
    /** The scene whose words are shown, or were the last to be. */
    readonly last: number;
    readonly isShown: boolean;
}

/** Between the two places of a change either scene can be recognised, so there the reader stays in the one they came from. */
const sceneAt = (goal: number, before: number): number => {
    const least = CHANGES.filter(([, back]) => goal > back.come).length;
    const most = CHANGES.filter(([on]) => goal > on.come).length;
    return Math.min(most, Math.max(least, before));
};

const hasLeft = (from: number, to: number, progress: number): boolean =>
    to > from ? progress > (CHANGES[from]?.[0].leave ?? 0) : progress < (CHANGES[from - 1]?.[1].leave ?? 0);

const hasCome = (from: number, to: number, progress: number): boolean =>
    Math.abs(to - from) !== 1 ||
    (to > from ? progress > (CHANGES[from]?.[0].come ?? 0) : progress <= (CHANGES[to]?.[1].come ?? 0));

export const wordsAt = (goal: number): Words => {
    const scene = sceneAt(goal, Math.round(goal));
    return { scene, last: scene, isShown: true };
};

export const followWords = ({ scene: before, last, isShown }: Words, { goal, progress, page, cut }: Travel): Words => {
    const scene = sceneAt(goal, before);
    if (isShown && (last === scene || (cut === 0 && !hasLeft(last, scene, progress)))) {
        return { scene, last, isShown };
    }
    const isDue = cut === 0 && Math.abs(page) < CALM && hasCome(last, scene, progress);
    return isDue ? { scene, last: scene, isShown: true } : { scene, last, isShown: false };
};

import type { Travel } from './pace';

interface Change {
    readonly leave: number;
    readonly come: number;
}

/**
 * Which words stand beside the picture: those of the scene the reader is going to. They come when its first object enters
 * the picture, or at once for a reader who skips a scene, and not at all in a scene that is only passed. The words before
 * them go when their scene starts to come apart.
 *
 * For each way between two scenes, first going on and then coming back: where the old words leave, and where the new ones
 * come. A little before the object they belong to, because fading in takes them as long as it takes to fly in.
 */
const CHANGES: readonly (readonly [Change, Change])[] = [
    [
        { leave: 0.22, come: 0.35 },
        { leave: 0.92, come: 0.6 }
    ],
    [
        { leave: 1.2, come: 1.3 },
        { leave: 1.93, come: 1.83 }
    ],
    [
        { leave: 2.12, come: 2.42 },
        { leave: 2.9, come: 2.6 }
    ],
    /* Going on, the big job first gets its turn: "fits" has lit up, and its paper comes down on it. */
    [
        { leave: 3.38, come: 3.52 },
        { leave: 3.9, come: 3.72 }
    ],
    [
        { leave: 4.28, come: 4.4 },
        { leave: 4.86, come: 4.6 }
    ],
    [
        { leave: 5.2, come: 5.36 },
        { leave: 5.66, come: 5.46 }
    ]
];
/** A page slower than this, in scenes a second, has nearly got where its reader wants it. Before, the next swipe may follow. */
const CALM = 0.6;
/** Faster than this and away from a scene, the reader is on the way to the next one. */
const AWAY = 0.3;
/** Words that came less than this many seconds ago go again when the reader swipes on: they would only flash. */
export const FRESH = 0.25;

export interface Words {
    /** The scene the reader is going to, or is in. */
    readonly scene: number;
    /** The scene whose words are shown, or were the last to be. */
    readonly last: number;
    readonly isShown: boolean;
    /** For how many seconds they have been shown. */
    readonly age: number;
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

const isLeft = (scene: number, { goal, page }: Travel): boolean =>
    Math.sign(goal - scene) === Math.sign(page) && Math.abs(page) > AWAY;

const isPassed = (scene: number, travel: Travel): boolean => Math.abs(travel.page) > CALM || isLeft(scene, travel);

export const wordsAt = (goal: number): Words => {
    const scene = sceneAt(goal, Math.round(goal));
    return { scene, last: scene, isShown: true, age: FRESH };
};

export const followWords = ({ scene: before, last, isShown, age }: Words, travel: Travel, seconds: number): Words => {
    const { goal, progress, cut } = travel;
    const scene = sceneAt(goal, before);
    const isKept =
        last === scene ? age >= FRESH || !isLeft(scene, travel) : cut === 0 && !hasLeft(last, scene, progress);
    if (isShown && isKept) {
        return { scene, last, isShown, age: age + seconds };
    }
    /* Words that were taken back were never read: the next ones need not wait for their place after them. */
    const told = isShown && last === scene ? Infinity : last;
    const isDue = cut === 0 && !isPassed(scene, travel) && hasCome(told, scene, progress);
    return isDue ? { scene, last: scene, isShown: true, age: 0 } : { scene, last: told, isShown: false, age: 0 };
};

import type { Travel } from './pace';

interface Change {
    readonly leave: number;
    readonly come: number;
}

/**
 * The words follow the picture: those of a scene go when it starts to come apart, and those of the next one come with its
 * first object. The words of a scene that the picture only hurries through do not come.
 *
 * For each way between two scenes, first going on and then coming back: where the old words leave, and where the new ones
 * come. A little before the object they belong to, because fading in takes them as long as it takes to fly in.
 */
export const CHANGES: readonly (readonly [Change, Change])[] = [
    [
        { leave: 0.22, come: 0.35 },
        { leave: 0.92, come: 0.6 }
    ],
    /* Going on, only the camera moves for a while. A drag that falls back does so before half way, and changes no words. */
    [
        { leave: 1.5, come: 1.52 },
        { leave: 1.74, come: 1.66 }
    ],
    [
        { leave: 2.23, come: 2.42 },
        { leave: 2.87, come: 2.6 }
    ],
    /* Going on, the big job first gets its turn. The next words are read when it has finished and the host goes quiet. */
    [
        { leave: 3.47, come: 3.61 },
        { leave: 3.9, come: 3.72 }
    ],
    [
        { leave: 4.3, come: 4.44 },
        { leave: 4.8, come: 4.49 }
    ],
    [
        { leave: 5.2, come: 5.38 },
        { leave: 5.66, come: 5.46 }
    ]
];

/**
 * For each way: up to here a picture that rests still shows the earlier scene, and from here on the next one. The words
 * change only for a reader who goes past it, so who stops on the way reads about what they see. It lies between the two
 * places where the words come, or there would be a rest without any.
 */
export const TURNS: readonly number[] = [0.45, 1.55, 2.5, 3.71, 4.46, 5.45];

export interface Words {
    /** The scene whose words the picture has last come to. */
    readonly scene: number;
    readonly isShown: boolean;
}

export const followWords = (words: Words, { goal, progress, way, cut }: Travel): Words => {
    const places = CHANGES.map(([on, back]) => (way > 0 ? on : back));
    const scene = places.filter(({ come }, index) => {
        const isGoalBeyond = goal > (TURNS[index] ?? NaN);
        return way > 0 ? progress > come && isGoalBeyond : progress > come || isGoalBeyond;
    }).length;
    const following = way > 0 ? scene : scene - 1;
    const isBefore = (place: number, change = place) => (change - place) * way >= 0;
    /* A reader who has not gone on to the next words is going to this scene, or is in it. */
    const isGoal = isBefore(goal, TURNS[following]);
    const isStillHere = words.isShown && words.scene === scene && isBefore(progress, places[following]?.leave);
    return { scene, isShown: cut === 0 && (isGoal || isStillHere) };
};

export const wordsAt = (travel: Travel): Words => followWords({ scene: 0, isShown: false }, travel);

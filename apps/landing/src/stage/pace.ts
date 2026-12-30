/*
 * The pace of the whole story. To make it calmer or brisker, change the third number of a row below; one scene takes
 * about as many seconds as its stretches divided by their speeds.
 */

/** Where nothing on the picture moves, in scenes a second. */
const QUIET = 1.1;
/**
 * The stretches of the way in which boxes, camera or paper move, and how fast the picture passes them: from, to, scenes
 * a second. Things move only in the middle of most ways, so an even speed would rush just what there is to see.
 */
const BUSY: readonly (readonly [number, number, number])[] = [
    [0.24, 0.56, 0.25],
    [0.76, 0.9, 0.45],
    [1.3, 1.7, 0.29],
    [2.28, 2.42, 0.45],
    [2.46, 2.74, 0.24],
    [3.05, 3.16, 0.27],
    [3.37, 3.42, 0.18],
    [3.44, 3.86, 0.42],
    [4.28, 4.72, 0.28],
    [5.26, 5.62, 0.31],
    [5.64, 5.84, 0.45]
];
/** Over this much of the way the picture slows down for a stretch, and gets going again after it. */
const EDGE = 0.08;
/** For a reader who is already on the way to the scene after this one: the rest of this change is only passed. */
const HURRY = 1.7;
/** How fast the picture gets under way and comes to rest, in scenes a second, each second. */
const START = 6;
const STOP = 2;
/** A page that comes back faster than this, in scenes a second, has been turned round by its reader. */
const TURN = 0.3;
/** Closer than this the picture follows the page: under a slow finger, and at the end of the way. */
const NEAR = 0.15;
const CLOSE = 14;
/** From here on the picture is not played but cut, in scenes. It comes back this much before its goal. */
const FAR = 2;
const LEAD = 0.5;
/** Further from its goal than this, the picture still shows the scene before, and the new words wait for it. */
const ELSEWHERE = 0.45;
/** The time the picture has to fade before a cut, in seconds; `story.css` does it. */
const FADE = 0.13;
/** The speed of the page is taken over about so many seconds: it does not move in every frame. */
const SPAN = 0.05;
/** The same at 30, 60 and 120 frames a second. */
const STEP = 1 / 240;

/** Where the picture is on its way through the story. */
export interface Travel {
    readonly progress: number;
    /** Toward higher numbers, in scenes a second. */
    readonly speed: number;
    /** Where the reader was a frame ago, and how fast the page moves. */
    readonly goal: number;
    readonly page: number;
    /** For how long the picture has been out of sight for a cut. */
    readonly cut: number;
}

export const restAt = (goal: number): Travel => ({ progress: goal, speed: 0, goal, page: 0, cut: 0 });

export const isElsewhere = ({ progress, goal, cut }: Travel): boolean => {
    const left = Math.abs(goal - progress);
    return cut > 0 || left > ELSEWHERE || (left > NEAR && Math.round(progress) !== Math.round(goal));
};

const clamp = (value: number): number => Math.min(1, Math.max(0, value));

/** The speed that suits what happens at this place. */
const tempoAt = (progress: number): number =>
    Math.min(...BUSY.map(([from, to, speed]) => speed + (QUIET - speed) * clamp(Math.max(from - progress, progress - to) / EDGE)));

const step = (travel: Travel, goal: number, time: number): Travel => {
    const { progress, speed, page } = travel;
    const way = Math.sign(goal - progress);
    const left = Math.abs(goal - progress);
    /* A reader who turns back turns the picture round at once, or stops it until the page has come back to it. */
    const before = Math.max(0, speed * way);
    const tempo = tempoAt(progress);
    const beyond = way > 0 ? goal - Math.floor(progress) - 1 : Math.ceil(progress) - 1 - goal;
    const pace = page * way < -TURN ? 0 : tempo + (HURRY - tempo) * clamp(beyond * 4);
    const next = Math.min(
        before + START * time,
        Math.max(before - START * time, left < NEAR ? Infinity : pace),
        Math.max(0, page * way) + Math.min(Math.sqrt(2 * STOP * left), CLOSE * left)
    );
    return left - next * time < 0.0004
        ? { ...travel, progress: goal, speed: 0 }
        : { ...travel, progress: progress + way * next * time, speed: way * next };
};

/**
 * Moves the picture on toward the reader's place. It has a pace of its own, because one swipe carries the page a whole
 * scene in half a second. Far behind, it fades, waits for the page to slow down, and comes back for the end of the way.
 */
export const followPage = (travel: Travel, goal: number, delta: number): Travel => {
    const left = goal - travel.progress;
    const page = travel.page + ((goal - travel.goal) / Math.max(delta, STEP) - travel.page) * (1 - Math.exp(-delta / SPAN));
    if (travel.cut > 0 || Math.abs(left) > FAR) {
        const cut = travel.cut + delta;
        if (cut < FADE || Math.abs(page) > QUIET) {
            return { ...travel, speed: 0, goal, page, cut };
        }
        const near = goal - Math.sign(left) * Math.min(Math.abs(left), LEAD);
        return { progress: near, speed: 0, goal, page, cut: 0 };
    }
    const steps = Math.ceil(delta / STEP);
    return Array.from({ length: steps }).reduce<Travel>(at => step(at, goal, delta / steps), { ...travel, goal, page });
};

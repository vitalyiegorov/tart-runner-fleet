/*
 * The pace of the whole story. To make it calmer or brisker, change the speeds of a row below; one scene takes about as
 * many seconds as its stretches divided by their speeds.
 */

/** Where nothing on the picture moves, in scenes a second. */
const QUIET = 1.1;
/**
 * The stretches of the way in which boxes, camera or paper move, and how fast the picture passes them: from, to, scenes
 * a second going on, and coming back. Things move only in the middle of most ways, so an even speed would rush just what
 * there is to see. What leaves goes faster than what comes: until the next scene enters, no words can stand there.
 */
const BUSY: readonly (readonly [number, number, number, number])[] = [
    [0.24, 0.36, 0.34, 0.2],
    [0.42, 0.56, 0.22, 0.4],
    [0.76, 0.9, 0.4, 0.7],
    [1.3, 1.7, 0.29, 0.29],
    [2, 2.15, 0.35, 0.18],
    [2.2, 2.42, 0.9, 0.31],
    [2.46, 2.74, 0.26, 0.56],
    [3.04, 3.86, 0.43, 0.42],
    [4.2, 4.3, 1, 0.16],
    [4.3, 4.46, 0.36, 0.4],
    [4.48, 4.72, 0.27, 0.75],
    [5.26, 5.36, 0.4, 0.2],
    [5.38, 5.62, 0.31, 0.55],
    [5.64, 5.84, 0.45, 0.45]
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
/**
 * The browser pulls the page back a little when a finger lets go of it and takes hold again. The picture turns back only
 * for a reader who goes further than this, starts from a page at rest, or stays there.
 */
const SLACK = 0.1;
const STILL = 0.02;
/** Closer than this the picture follows the page: under a slow finger, and at the end of the way. */
const NEAR = 0.1;
const CLOSE = 14;
/** From here on the picture is not played but cut, in scenes. */
const FAR = 1.9;
/** The time the picture has to fade before a cut, in seconds; `story.css` does it. */
const FADE = 0.13;
/** A page that stops this close to a scene has arrived there, and the cut need not wait any longer. */
const THERE = 0.05;
/** The speed of the page is taken over about so many seconds: it does not move in every frame. */
const SPAN = 0.05;
/** No finger is faster, in scenes a second. A page that jumps to a link in one frame has not moved, but arrived. */
const FASTEST = 12;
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
    /** Which way the picture goes, or went last: 1 to higher numbers, -1 back. */
    readonly way: number;
    /** For how long the picture has been out of sight for a cut. */
    readonly cut: number;
}

export const restAt = (goal: number, way = 1): Travel => ({ progress: goal, speed: 0, goal, page: 0, way, cut: 0 });

const clamp = (value: number): number => Math.min(1, Math.max(0, value));

/** The speed that suits what happens at this place, on the way to higher numbers or back. */
const tempoAt = (progress: number, way: number): number =>
    Math.min(
        ...BUSY.map(([from, to, on, back]) => {
            const speed = way > 0 ? on : back;
            return speed + (QUIET - speed) * clamp(Math.max(from - progress, progress - to) / EDGE);
        })
    );

const step = (travel: Travel, goal: number, time: number): Travel => {
    const { progress, speed, page } = travel;
    const way = Math.sign(goal - progress);
    const left = Math.abs(goal - progress);
    /* A reader who turns back turns the picture round at once, or stops it until the page has come back to it. */
    const before = Math.max(0, speed * way);
    const tempo = tempoAt(progress, way);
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
 * scene in half a second. Far behind, it fades, waits for the page to slow down, and comes back where the reader is.
 */
export const followPage = (travel: Travel, goal: number, delta: number): Travel => {
    const left = goal - travel.progress;
    const moved = Math.max(-FASTEST, Math.min(FASTEST, (goal - travel.goal) / Math.max(delta, STEP)));
    const page = travel.page + (moved - travel.page) * (1 - Math.exp(-delta / SPAN));
    if (travel.cut > 0 || Math.abs(left) > FAR) {
        const cut = travel.cut + delta;
        const isThere = Math.abs(moved) < QUIET && Math.abs(goal - Math.round(goal)) < THERE;
        if (cut < FADE || (Math.abs(page) > QUIET && !isThere)) {
            return { ...travel, speed: 0, goal, page, cut };
        }
        return { ...restAt(goal, Math.sign(left) || travel.way), page };
    }
    const isBehind = left * travel.way < 0;
    const isAtRest = Math.abs(travel.page) < STILL;
    const isTurned = isBehind && (left * travel.way < -SLACK || (isAtRest && travel.progress === travel.goal));
    if (isBehind && !isTurned && !isAtRest) {
        return { ...travel, speed: 0, goal, page };
    }
    const way = isTurned ? -travel.way : travel.way;
    const steps = Math.ceil(delta / STEP);
    return Array.from({ length: steps }).reduce<Travel>(at => step(at, goal, delta / steps), { ...travel, goal, page, way });
};

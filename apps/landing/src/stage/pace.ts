import { storyDensity } from './story-clock';

/** In scenes a second. A slower page is followed as it moves; a swipe or a wheel only says where to go. */
const LIMIT = 0.85;
/** In story seconds a second: where much happens at once, the picture takes longer over it. */
const CLOCK_LIMIT = 13;
/** How fast the picture gets under way and comes to rest, in scenes a second, each second. */
const START = 4;
const STOP = 2;
/** Closer than this the page is followed directly: a tenth of a second behind it at most. */
const CLOSE = 14;
/** From here on the picture is not played but cut, in scenes. It comes back this much before its goal. */
const FAR = 1.5;
const LEAD = 0.5;
/** The time the picture has to fade before a cut, in seconds; `story.css` does it. */
const FADE = 0.13;
/** The same at 30, 60 and 120 frames a second. */
const STEP = 1 / 240;

/** Where the picture is on its way through the story. */
export interface Travel {
    readonly progress: number;
    /** Toward higher numbers, in scenes a second. */
    readonly speed: number;
    /** Where the reader was a frame ago. */
    readonly goal: number;
    /** For how long the picture has been out of sight for a cut. */
    readonly cut: number;
}

export const restAt = (goal: number): Travel => ({ progress: goal, speed: 0, goal, cut: 0 });

const step = ({ progress, speed }: Travel, goal: number, time: number): Travel => {
    const way = Math.sign(goal - progress);
    const left = Math.abs(goal - progress);
    /* A reader who turns back turns the picture round at once. */
    const before = Math.max(0, speed * way);
    const limit = Math.min(LIMIT, CLOCK_LIMIT / storyDensity(progress)) * Math.max(1, left);
    const next = Math.min(before + START * time, Math.max(before - START * time, limit), Math.sqrt(2 * STOP * left), CLOSE * left);
    return left - next * time < 0.0004 ? restAt(goal) : { progress: progress + way * next * time, speed: way * next, goal, cut: 0 };
};

/**
 * Moves the picture on toward the reader's place. It has a pace of its own, because one swipe carries the page a whole
 * scene in half a second. Far behind, it fades, waits for the page to slow down, and comes back for the end of the way.
 */
export const followPage = (travel: Travel, goal: number, delta: number): Travel => {
    const left = goal - travel.progress;
    if (travel.cut > 0 || Math.abs(left) > FAR) {
        const cut = travel.cut + delta;
        const isPassing = Math.abs(goal - travel.goal) > LIMIT * 2 * delta;
        if (cut < FADE || isPassing) {
            return { ...travel, speed: 0, goal, cut };
        }
        const near = goal - Math.sign(left) * Math.min(Math.abs(left), LEAD);
        return { progress: near, speed: Math.sign(left) * LIMIT, goal, cut: 0 };
    }
    const steps = Math.ceil(delta / STEP);
    return Array.from({ length: steps }).reduce<Travel>(at => step(at, goal, delta / steps), { ...travel, goal });
};

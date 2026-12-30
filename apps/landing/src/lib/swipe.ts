/** A page that is let go glides on for about this many milliseconds of its speed. */
const GLIDE = 500;
/** Speed is taken over this many milliseconds: from one frame to the next it jumps about. */
const SPAN = 100;
const LEAST_SPAN = 40;
/** A glide this much longer than the way to the next rest is caught. The words change half way to the one after it. */
const TOO_FAR = 1.3;
/** Longer than the longest pause between two frames of one swipe. */
const PAUSE = 250;

interface Place {
    readonly top: number;
    readonly at: number;
}

/**
 * One swipe on a trackpad never skips a scene. While the page moves so fast that it would glide past the next place of
 * rest, the browser's own snapping is on, and it ends there. At any other time it is off: it would pull the page back
 * after every notch of a mouse wheel. A touch screen has no notches, so there `story.css` leaves it on: iOS 26 jumps
 * back to its last stop when snapping is switched on under a finger.
 */
export const catchSwipes = (story: HTMLElement, signal: AbortSignal) => {
    const { dataset } = document.documentElement;
    const rests = [...story.querySelectorAll('.scene-rest')];
    let pushed = -Infinity;
    let places: readonly Place[] = [];
    let end: ReturnType<typeof setTimeout> | undefined;
    const release = () => {
        delete dataset.swiped;
    };
    /* The fading tail of a trackpad's swipe is still that swipe, also when the page stands already. */
    const wait = () => {
        clearTimeout(end);
        end = setTimeout(release, PAUSE);
    };
    const push = () => {
        pushed = performance.now();
        wait();
    };
    const follow = () => {
        const now = { top: window.scrollY, at: performance.now() };
        /* On a slow machine one frame may be longer than all of that. */
        places = [...places.filter((place, index) => now.at - place.at < SPAN || index === places.length - 1), now];
        const [from = now] = places;
        const span = now.at - from.at;
        wait();
        if (now.at - pushed > SPAN || span < LEAST_SPAN) {
            return;
        }
        const glide = ((now.top - from.top) / span) * GLIDE;
        const next = Math.min(...rests.map(rest => rest.getBoundingClientRect().top * Math.sign(glide)).filter(way => way > 1));
        if (next * TOO_FAR < Math.abs(glide)) {
            dataset.swiped = '';
        } else if (next === Infinity && Math.abs(glide) > window.innerHeight / 4) {
            release();
        }
    };
    window.addEventListener('wheel', push, { passive: true, signal });
    window.addEventListener('scroll', follow, { passive: true, signal });
    signal.addEventListener('abort', release);
};

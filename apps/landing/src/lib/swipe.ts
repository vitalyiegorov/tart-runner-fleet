/** A page that is let go glides on for about this many milliseconds of its speed. */
const GLIDE = 330;
/** Speed is taken over this many milliseconds: from one frame to the next it jumps about. */
const SPAN = 100;
const LEAST_SPAN = 40;
/** Less than this many pixels within that time is no swipe but reading on. One notch of a wheel is at most 120. */
const LEAST_WAY = 150;
/** The next swipe may start in the tail of the last one. A rest this near, in windows, is where it starts from. */
const NEAR = 0.2;
/** Longer than the longest pause between two frames of one swipe. */
const PAUSE = 250;

interface Place {
    readonly top: number;
    readonly at: number;
}

/**
 * What to do about a page that will glide on by `glide` pixels, in a window of this height with the places of rest at
 * `tops`. Down is positive, and the window's own top is 0.
 */
export const judgeGlide = (glide: number, tops: readonly number[], height: number): 'catch' | 'leave' | 'let go' => {
    const reach = Math.abs(glide);
    const ways = tops.map(top => top * Math.sign(glide));
    const next = Math.min(...ways.filter(way => way > 1));
    const behind = Math.max(...ways.filter(way => way <= 1));
    if (next === Infinity) {
        return 'let go';
    }
    const middle = behind === -Infinity ? next : (next + behind) / 2;
    return reach > middle && next > height * NEAR ? 'catch' : 'leave';
};

/**
 * One swipe on a trackpad is one scene. While the page moves so fast that it would glide more than half way to the next
 * place of rest, or past it, the browser's own snapping is on, and it ends there: ended short of it, the next swipe
 * would seem to do nothing. At any other time it is off: it would pull the page back after every notch of a mouse
 * wheel. A touch screen has no notches, so there `story.css` leaves it on: iOS 26 jumps back to its last stop when
 * snapping is switched on under a finger.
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
        const way = now.top - from.top;
        if (now.at - pushed > SPAN || span < LEAST_SPAN || Math.abs(way) < LEAST_WAY) {
            return;
        }
        const glide = (way / span) * GLIDE;
        const tops = rests.map(rest => rest.getBoundingClientRect().top);
        const verdict = judgeGlide(glide, tops, window.innerHeight);
        if (verdict === 'catch') {
            dataset.swiped = '';
        } else if (verdict === 'let go') {
            release();
        }
    };
    window.addEventListener('wheel', push, { passive: true, signal });
    window.addEventListener('scroll', follow, { passive: true, signal });
    signal.addEventListener('abort', release);
};

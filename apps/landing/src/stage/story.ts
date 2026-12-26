import { compose } from './compose';
import { composeEncore } from './encore';
import { DARK, advanceGaze, createGaze } from './gaze';
import { hang, spotNow } from './hang';
import { measureStory, progressAt } from './measure';
import { grow } from './shapes';
import { createStage } from './stage';
import { storyStep } from './story-clock';

import type { Gaze } from './gaze';
import type { Places } from './hang';
import type { Playground } from './playground';

export interface StoryOptions extends Places {
    readonly canvas: HTMLCanvasElement;
    readonly playground: Playground;
    readonly signal: AbortSignal;
}

interface Loop {
    readonly wake: () => void;
    readonly rest: () => void;
    readonly refit: () => void;
}

const MAX_RATIO = 2;
/** A plain monitor gets a finer picture than it has pixels, as long as the machine keeps up. */
const MIN_RATIO = 1.5;
const SLOW_FRAME = 0.024;
const SLOW_LIMIT = 30;
const QUEUE_FROM = 5.35;
const TALL_BREAK = 900;

/** The switch in the header writes it; see `components/motion-switch.tsx`. */
const isPaused = (): boolean => 'paused' in document.documentElement.dataset;

/** Ticks off the steps of a runner's life that have happened by now. */
const markSteps = (steps: readonly Element[], progress: number) => {
    const done = storyStep(progress);
    steps.forEach((step, index) => {
        step.toggleAttribute('data-done', index <= done);
    });
};

/** Wires the loop to what can start, stop or resize it. */
const listen = ({ story, closing, canvas, signal }: StoryOptions, { wake, rest, refit }: Loop) => {
    const sizes = new ResizeObserver(refit);
    const sight = new IntersectionObserver(() => {
        if (spotNow({ story, closing }) === 'none') {
            rest();
        } else {
            wake();
        }
    });
    const theme = new MutationObserver(wake);
    sizes.observe(canvas);
    sizes.observe(story);
    sight.observe(story);
    sight.observe(closing);
    theme.observe(document.documentElement, { attributeFilter: ['data-theme', 'data-paused'] });
    window.addEventListener('scroll', wake, { passive: true, signal });
    window.matchMedia(DARK).addEventListener('change', wake, { signal });
    document.addEventListener('visibilitychange', wake, { signal });
    signal.addEventListener('abort', () => {
        rest();
        sizes.disconnect();
        sight.disconnect();
        theme.disconnect();
    });
};

/** The section the reader came for, or the one they had scrolled to by now. */
const findPlace = (): Element | undefined => {
    const target = document.querySelector(':target');
    const [visit] = performance.getEntriesByType('navigation');
    const isFresh = visit instanceof PerformanceNavigationTiming && visit.type === 'navigate';
    if (target !== null && isFresh) {
        return target;
    }
    const sections = [...document.querySelectorAll('main section')];
    return window.scrollY > 0 ? sections.findLast(section => section.getBoundingClientRect().top < window.innerHeight / 2) : undefined;
};

/** The live scenes are taller than the printed ones, so the reader is put back in their place. */
const goLive = ({ story, closing }: Places) => {
    const place = findPlace();
    story.dataset.live = '';
    delete story.dataset.still;
    closing.dataset.live = '';
    place?.scrollIntoView({ behavior: 'instant' });
};

const followPointer = (gaze: Gaze, signal: AbortSignal) => {
    window.addEventListener(
        'pointermove',
        event => {
            if (event.pointerType === 'mouse' && !isPaused()) {
                gaze.aimed = [(event.clientX / window.innerWidth) * 2 - 1, (event.clientY / window.innerHeight) * 2 - 1];
            }
        },
        { passive: true, signal }
    );
};

export const runStory = (options: StoryOptions) => {
    const { story, closing, canvas, playground, signal } = options;
    const stage = createStage(canvas);
    const steps = [...story.querySelectorAll('.steps li')];
    const gaze = createGaze();
    let measure = measureStory(story, canvas.clientHeight);
    const least = Math.min(window.devicePixelRatio, MIN_RATIO);
    let ratio = Math.min(Math.max(window.devicePixelRatio, MIN_RATIO), MAX_RATIO);
    let frame = 0;
    let last = 0;
    let slow = 0;
    let seconds = 0;
    let own = playground.read().draft;
    let encoreFrom = 0;
    let spot = spotNow(options);

    const draw = () => {
        const aspect = canvas.clientWidth / canvas.clientHeight;
        if (spot === 'closing') {
            const isTall = closing.clientWidth < TALL_BREAK;
            stage.draw(composeEncore({ ...gaze, seconds: seconds - encoreFrom, own, isTall, aspect, height: canvas.clientHeight }));
            return;
        }
        const { draft } = playground.read();
        const queue = gaze.progress > QUEUE_FROM ? playground.tick(seconds) : [];
        markSteps(steps, gaze.progress);
        stage.draw(compose({ ...gaze, seconds, queue, draft, own, measure, aspect }));
    };
    const resize = () => {
        stage.resize(Math.round(canvas.clientWidth * ratio), Math.round(canvas.clientHeight * ratio));
    };
    const pace = (delta: number) => {
        slow = delta > SLOW_FRAME ? slow + 1 : Math.max(0, slow - 1);
        if (slow > SLOW_LIMIT && ratio > least) {
            ratio = Math.max(least, ratio * 0.8);
            slow = 0;
            resize();
        }
    };
    const tick = (now: number) => {
        const delta = Math.min(Math.max((now - last) / 1000, 0), 0.05);
        last = now;
        pace(delta);
        const before = spot;
        spot = spotNow(options);
        if (spot === 'closing' && before !== 'closing') {
            encoreFrom = seconds;
        }
        hang(canvas, options, spot);
        seconds += isPaused() ? 0 : delta;
        own = grow(own, playground.read().draft, 1 - Math.exp(-delta * 11));
        const hasArrived = advanceGaze(gaze, { stops: measure.stops, playground, delta });
        draw();
        frame = isPaused() && hasArrived ? 0 : requestAnimationFrame(tick);
    };
    const wake = () => {
        if (frame === 0 && spotNow(options) !== 'none') {
            last = performance.now();
            frame = requestAnimationFrame(tick);
        }
    };
    const rest = () => {
        cancelAnimationFrame(frame);
        frame = 0;
    };
    const refit = () => {
        if (spot !== 'closing') {
            measure = measureStory(story, canvas.clientHeight);
        }
        gaze.progress = progressAt(measure.stops, window.scrollY);
        resize();
        draw();
        wake();
    };

    goLive(options);
    refit();
    listen(options, { wake, rest, refit });
    followPointer(gaze, signal);
    signal.addEventListener('abort', stage.dispose);
};

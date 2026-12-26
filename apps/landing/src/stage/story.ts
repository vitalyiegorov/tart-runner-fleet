import { compose } from './compose';
import { composeEncore } from './encore';
import { advanceGaze, createGaze } from './gaze';
import { hang, spotNow } from './hang';
import { TALL_BREAK, measureStory, progressAt } from './measure';
import { canStart } from './playground';
import { grow } from './shapes';
import { createStage } from './stage';
import { storyStep } from './story-clock';

import type { Gaze } from './gaze';
import type { Places } from './hang';
import type { Playground } from './playground';
import type { Stage } from './stage';

import { DARK } from '@/lib/theme';

interface StoryOptions extends Places {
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
const FINE_RATIO = 1.5;
const MIN_RATIO = 1;
const SLOW_FRAME = 0.024;
const SLOW_LIMIT = 30;
const QUEUE_FROM = 5.35;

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
const listen = ({ story, closing, canvas, playground, signal }: StoryOptions, { wake, rest, refit }: Loop) => {
    const sizes = new ResizeObserver(refit);
    const sight = new IntersectionObserver(() => {
        if (spotNow({ story, closing }) === 'none') {
            rest();
        } else {
            wake();
        }
    });
    const theme = new MutationObserver(wake);
    const leaveQueue = playground.subscribe(wake);
    sizes.observe(canvas);
    sizes.observe(story);
    sight.observe(story);
    sight.observe(closing);
    theme.observe(document.documentElement, { attributeFilter: ['data-theme', 'data-paused'] });
    /* A control of a scene that is not on stage would take the focus unseen. */
    story.addEventListener(
        'focusin',
        ({ target }) => {
            if (target instanceof Element && target.matches(':focus-visible')) {
                target.closest('.scene')?.scrollIntoView({ behavior: 'instant' });
            }
        },
        { signal }
    );
    window.addEventListener('scroll', wake, { passive: true, signal });
    window.matchMedia(DARK).addEventListener('change', wake, { signal });
    document.addEventListener('visibilitychange', wake, { signal });
    signal.addEventListener('abort', () => {
        rest();
        leaveQueue();
        sizes.disconnect();
        sight.disconnect();
        theme.disconnect();
    });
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

/** Fits the picture to its canvas, and makes it coarser while the machine cannot keep up. */
const createSize = (canvas: HTMLCanvasElement, stage: Stage) => {
    let ratio = Math.min(Math.max(window.devicePixelRatio, FINE_RATIO), MAX_RATIO);
    let slow = 0;
    const fit = () => {
        stage.resize(Math.round(canvas.clientWidth * ratio), Math.round(canvas.clientHeight * ratio));
    };
    const pace = (delta: number) => {
        slow = delta > SLOW_FRAME ? slow + 1 : Math.max(0, slow - 1);
        if (slow > SLOW_LIMIT && ratio > MIN_RATIO) {
            ratio = Math.max(MIN_RATIO, ratio * 0.8);
            slow = 0;
            fit();
        }
    };
    return { fit, pace };
};

export const runStory = (options: StoryOptions) => {
    const { story, closing, canvas, playground, signal } = options;
    const stage = createStage(canvas);
    signal.addEventListener('abort', stage.dispose);
    const steps = [...story.querySelectorAll('.steps li')];
    const gaze = createGaze();
    const size = createSize(canvas, stage);
    let measure = measureStory(story, canvas.clientHeight);
    let frame = 0;
    let last = 0;
    let seconds = 0;
    let own = playground.read().draft;
    let encoreFrom = 0;
    let spot = spotNow(options);

    /** `passed` is how much time the demonstration has lived through since the last picture. */
    const draw = (passed: number) => {
        const aspect = canvas.clientWidth / canvas.clientHeight;
        if (spot === 'closing') {
            const isTall = closing.clientWidth < TALL_BREAK;
            stage.draw(composeEncore({ ...gaze, seconds: seconds - encoreFrom, own, isTall, aspect, height: canvas.clientHeight }));
            return;
        }
        const queue = playground.tick(gaze.progress > QUEUE_FROM ? passed : 0);
        markSteps(steps, gaze.progress);
        stage.draw(compose({ ...gaze, seconds, queue, canStart: canStart(playground.read()), own, measure, aspect }));
    };
    const tick = (now: number) => {
        const delta = Math.min(Math.max((now - last) / 1000, 0), 0.05);
        last = now;
        size.pace(delta);
        const before = spot;
        spot = spotNow(options);
        if (spot === 'closing' && before !== 'closing') {
            encoreFrom = seconds;
        }
        if (spot === 'none') {
            frame = 0;
            return;
        }
        hang(canvas, options, spot);
        if (spot === 'story' && before !== 'story') {
            measure = measureStory(story, canvas.clientHeight);
        }
        const passed = isPaused() ? 0 : delta;
        seconds += passed;
        const { draft } = playground.read();
        own = grow(own, draft, 1 - Math.exp(-delta * 11));
        const isGrown = own.cpu === draft.cpu && own.memory === draft.memory;
        const hasArrived = advanceGaze(gaze, { stops: measure.stops, playground, delta });
        draw(passed);
        frame = isPaused() && hasArrived && isGrown ? 0 : requestAnimationFrame(tick);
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
        /* On paper there is no picture. */
        if (canvas.clientHeight === 0) {
            return;
        }
        if (spot !== 'closing') {
            measure = measureStory(story, canvas.clientHeight);
        }
        gaze.progress = progressAt(measure.stops, window.scrollY);
        size.fit();
        draw(0);
        wake();
    };

    story.dataset.live = '';
    closing.dataset.live = '';
    hang(canvas, options, spot);
    refit();
    listen(options, { wake, rest, refit });
    followPointer(gaze, signal);
};

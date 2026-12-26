import { compose } from './compose';
import { composeEncore } from './encore';
import { advanceGaze, createGaze } from './gaze';
import { hang, spotNow } from './hang';
import { measureStory, progressAt } from './measure';
import { canStart } from './playground';
import { grow } from './shapes';
import { createSize, createStage } from './stage';
import { storyStep } from './story-clock';

import type { Gaze } from './gaze';
import type { Places } from './hang';
import type { Playground } from './playground';

import { DARK } from '@/lib/theme';

interface StoryOptions extends Places {
    readonly canvas: HTMLCanvasElement;
    readonly playground: Playground;
    readonly signal: AbortSignal;
}

interface Loop {
    readonly wake: () => void;
    readonly refit: () => void;
}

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
const listen = ({ story, canvas, playground, signal }: StoryOptions, { wake, refit }: Loop) => {
    const sizes = new ResizeObserver(refit);
    const theme = new MutationObserver(wake);
    const leaveQueue = playground.subscribe(wake);
    sizes.observe(canvas);
    sizes.observe(story);
    theme.observe(document.documentElement, { attributeFilter: ['data-theme', 'data-paused'] });
    /*
     * A control whose words have faded out would take the focus unseen, so its scene comes back on stage. Not when
     * the window hands the focus back to where it was: that reader has scrolled on.
     */
    let last: EventTarget | null = null;
    document.addEventListener(
        'focusin',
        ({ target }) => {
            const copy = target instanceof Element && target.matches(':focus-visible') ? target.closest('.scene-copy') : null;
            if (target !== last && copy !== null && getComputedStyle(copy).opacity !== '1') {
                copy.closest('.scene')?.scrollIntoView({ behavior: 'instant' });
            }
            last = target;
        },
        { signal }
    );
    window.addEventListener('scroll', wake, { passive: true, signal });
    window.matchMedia(DARK).addEventListener('change', wake, { signal });
    signal.addEventListener('abort', () => {
        leaveQueue();
        sizes.disconnect();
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

export const runStory = (options: StoryOptions) => {
    const { story, closing, canvas, playground, signal } = options;
    const stage = createStage(canvas);
    const steps = [...story.querySelectorAll('.steps li')];
    const gaze = createGaze();
    const size = createSize(canvas);
    let measure = measureStory(story, canvas.clientHeight);
    let frame = 0;
    let last = 0;
    let seconds = 0;
    let own = playground.read().draft;
    let encoreFrom = 0;
    let spot = spotNow(options);
    signal.addEventListener('abort', () => {
        cancelAnimationFrame(frame);
        stage.dispose();
    });

    /** `passed` is how much time the demonstration has lived through since the last picture. */
    const draw = (passed: number) => {
        const aspect = canvas.clientWidth / canvas.clientHeight;
        if (spot === 'closing') {
            const isTall = !window.matchMedia('(min-width: 900px)').matches;
            stage.draw(composeEncore({ ...gaze, seconds: seconds - encoreFrom, own, isTall, aspect, height: canvas.clientHeight }));
            return;
        }
        const queue = playground.tick(gaze.progress > QUEUE_FROM ? passed : 0);
        markSteps(steps, gaze.progress);
        stage.draw(compose({ ...gaze, seconds, queue, canStart: canStart(playground.read()), own, measure, aspect }));
    };
    const tick = (now: number) => {
        const elapsed = Math.max((now - last) / 1000, 0);
        const delta = Math.min(elapsed, 0.05);
        last = now;
        /* A page that was out of sight comes back with one long gap. That says nothing about the machine. */
        size.pace(Math.min(elapsed, 0.25));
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
    listen(options, { wake, refit });
    followPointer(gaze, signal);
};

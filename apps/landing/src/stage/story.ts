import { HERO_GONE, HERO_LIFT, compose } from './compose';
import { composeEncore } from './encore';
import { advanceGaze, createGaze, settleGaze } from './gaze';
import { SETTLE_EVENT, hang, spotNow } from './hang';
import { measureStory } from './measure';
import { canStart } from './playground';
import { grow } from './shapes';
import { createSize, createStage } from './stage';
import { tellPage } from './tell';

import type { Gaze } from './gaze';
import type { Places } from './hang';
import type { Measure } from './measure';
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

/** Measures the page again. The picture stands where the reader is, without having to get there. */
const remeasure = (gaze: Gaze, story: HTMLElement, canvas: HTMLCanvasElement): Measure => {
    const measure = measureStory(story, canvas.clientHeight);
    settleGaze(gaze, measure.stops);
    return measure;
};

/** Wires the loop to what can start, stop or resize it. */
const listen = ({ story, canvas, playground, signal }: StoryOptions, { wake, refit }: Loop) => {
    const sizes = new ResizeObserver(refit);
    const theme = new MutationObserver(wake);
    const leaveQueue = playground.subscribe(wake);
    sizes.observe(canvas);
    sizes.observe(story);
    theme.observe(document.documentElement, { attributeFilter: ['data-theme', 'data-paused'] });
    story.addEventListener(SETTLE_EVENT, refit, { signal });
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

/** The opening loop runs only while its boxes stand on the mat, and starts anew each time they come back. */
const createLoop = () => {
    let loop = 0;
    return (progress: number, passed: number): number => {
        if (progress > HERO_GONE) {
            loop = 0;
        } else if (progress < HERO_LIFT) {
            loop += passed;
        }
        return loop;
    };
};

export const runStory = (options: StoryOptions) => {
    const { story, closing, canvas, playground, signal } = options;
    const stage = createStage(canvas);
    const told = { canvas, scenes: [...story.querySelectorAll('.scene')], steps: [...story.querySelectorAll('.steps li')] };
    const gaze = createGaze();
    const size = createSize(canvas);
    let measure = remeasure(gaze, story, canvas);
    let frame = 0;
    let last = 0;
    let seconds = 0;
    let own = playground.read().draft;
    let encoreFrom = 0;
    const runLoop = createLoop();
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
        const { progress } = gaze.travel;
        const queue = playground.tick(progress > QUEUE_FROM ? passed : 0);
        tellPage(told, gaze);
        const loop = runLoop(progress, passed);
        stage.draw(compose({ ...gaze, progress, seconds, loop, queue, canStart: canStart(playground.read()), own, measure, aspect }));
    };
    const tick = (now: number) => {
        const elapsed = Math.max((now - last) / 1000, 0);
        const delta = Math.min(elapsed, 0.05);
        last = now;
        size.pace(elapsed);
        const before = spot;
        spot = spotNow(options);
        encoreFrom = spot === 'closing' && before !== 'closing' ? seconds : encoreFrom;
        if (spot === 'none') {
            frame = 0;
            return;
        }
        hang(canvas, options, spot);
        if (spot === 'story' && before !== 'story') {
            measure = remeasure(gaze, story, canvas);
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
            measure = remeasure(gaze, story, canvas);
        }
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

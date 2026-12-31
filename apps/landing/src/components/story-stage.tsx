'use client';

import { useEffect, useRef } from 'react';

import type { Places } from '@/stage/hang';

import { playground } from '@/lib/demo';
import { catchSwipes } from '@/lib/swipe';
import { LIVE, PRINTS_EVENT } from '@/lib/wait';
import { SETTLE_EVENT, isSeen } from '@/stage/hang';

/**
 * Whether the page itself stands in this scene. The picture follows a moment later, and until then shows the words of a
 * scene the reader has left. This near to their place of rest, the words of every scene with a control stay: the hero's,
 * the label's and the queue's (see CHANGES).
 */
const isAround = (scene: Element): boolean => {
    const rest = scene.querySelector('.scene-rest')?.getBoundingClientRect().top ?? Infinity;
    return Math.abs(rest) < scene.getBoundingClientRect().height * 0.25;
};

const skipFades = (story: HTMLElement) => {
    for (const fade of story.getAnimations({ subtree: true })) {
        if (fade instanceof CSSTransition) {
            fade.finish();
        }
    }
};

/**
 * The words of every scene stand in the window all along, most of them faded out. A control among those would
 * take the focus unseen, so its scene comes back on stage. Not when the window hands the focus back to where it
 * was: that reader has scrolled on. Picture and words stand there at once: nobody reads the focus on its way.
 * No script can stop a page that still glides in Chromium, so where that ends, the focus is looked at again.
 */
const revealFocus = (story: HTMLElement, signal: AbortSignal) => {
    let left: EventTarget | null = null;
    let isMoving = false;
    let isOpen = false;
    const reveal = () => {
        const scene = document.activeElement?.closest('.scene') ?? null;
        if (scene !== null && !(scene.matches('[data-now]') && isAround(scene))) {
            scene.scrollIntoView({ behavior: 'instant' });
            story.dispatchEvent(new Event(SETTLE_EVENT));
            skipFades(story);
        }
    };
    document.addEventListener(
        'focusout',
        ({ target }) => {
            left = document.hasFocus() ? null : target;
        },
        { signal }
    );
    document.addEventListener(
        'focusin',
        ({ target }) => {
            if (target !== left && target instanceof Element && target.matches(':focus-visible')) {
                isOpen = isMoving;
                reveal();
            }
        },
        { signal }
    );
    document.addEventListener(
        'scroll',
        () => {
            isMoving = true;
        },
        { passive: true, signal }
    );
    document.addEventListener(
        'scrollend',
        () => {
            isMoving = false;
            if (isOpen) {
                isOpen = false;
                reveal();
            }
        },
        { signal }
    );
};

const PULSE = 0.25;

/** Keeps the queue moving, while it is in sight, for readers who see the printed scenes instead of the live one. */
const runUnseen = (story: HTMLElement, page: AbortSignal) => {
    const queue = story.querySelector<HTMLElement>('.scene-queue');
    const timer = setInterval(() => {
        if (queue !== null && isSeen(queue)) {
            playground.tick(PULSE);
        }
    }, PULSE * 1000);
    page.addEventListener('abort', () => {
        clearInterval(timer);
    });
};

/** Everything the live picture needs is loaded after the page is readable. It ends with the page or when the prints are asked for. */
const goLive = (stage: HTMLElement, { story, closing }: Places, page: AbortSignal) => {
    const live = new AbortController();
    const { signal } = live;
    page.addEventListener('abort', () => {
        live.abort();
    });
    /* Not React's: it moves about the page, and once its context is gone it is of no more use. */
    const canvas = document.createElement('canvas');
    canvas.setAttribute('aria-hidden', 'true');
    stage.append(canvas);
    signal.addEventListener('abort', () => {
        canvas.remove();
    });
    const giveUp = () => {
        if (!signal.aborted) {
            story.dispatchEvent(new Event(PRINTS_EVENT));
        }
    };
    const showPrints = () => {
        live.abort();
        runUnseen(story, page);
    };
    const start = async () => {
        const [{ runStory }] = await Promise.all([import('@/stage/story'), document.fonts.ready]);
        if (!signal.aborted) {
            runStory({ story, closing, canvas, playground, signal });
        }
    };
    revealFocus(story, signal);
    catchSwipes(story, signal);
    story.addEventListener(PRINTS_EVENT, showPrints, { signal });
    canvas.addEventListener('webglcontextlost', giveUp, { signal });
    const welcome = window.matchMedia(LIVE);
    welcome.addEventListener('change', giveUp, { signal });
    /* The reader or the window may have changed while this script was on its way. */
    if (welcome.matches) {
        void start().catch(giveUp);
    } else {
        giveUp();
    }
};

/** The live picture behind the story, or the clock of the printed one. */
export const StoryStage = () => {
    const stageRef = useRef<HTMLDivElement>(null);

    useEffect(() => {
        const page = new AbortController();
        const stage = stageRef.current;
        const story = stage?.closest<HTMLElement>('.story') ?? null;
        const closing = document.querySelector<HTMLElement>('.closing-machine');
        if (stage !== null && story !== null && closing !== null) {
            story.dataset.ready = '';
            if ('still' in story.dataset) {
                runUnseen(story, page.signal);
            } else {
                goLive(stage, { story, closing }, page.signal);
            }
        }
        return () => {
            page.abort();
        };
    }, []);

    return <div ref={stageRef} className="story-stage" />;
};

'use client';

import { useEffect, useRef } from 'react';

import { playground } from '@/lib/demo';
import { PRINTS_EVENT } from '@/lib/wait';

const PULSE = 0.25;

/** Keeps the queue moving for readers who see the printed scenes instead of the live one. */
const runUnseen = () =>
    setInterval(() => {
        playground.tick(PULSE);
    }, PULSE * 1000);

/** The live picture behind the story. Everything it needs is loaded after the page is readable. */
export const StoryStage = () => {
    const stageRef = useRef<HTMLDivElement>(null);

    useEffect(() => {
        const stage = stageRef.current;
        const story = stage?.closest<HTMLElement>('.story');
        const closing = document.querySelector<HTMLElement>('.closing-machine');
        story?.toggleAttribute('data-ready', true);
        if (stage === null || story === null || story === undefined || closing === null || 'still' in story.dataset) {
            const timer = runUnseen();
            return () => {
                clearInterval(timer);
            };
        }
        const abort = new AbortController();
        const { signal } = abort;
        /* Not React's: it moves about the page, and once its context is gone it is of no more use. */
        const canvas = document.createElement('canvas');
        canvas.setAttribute('aria-hidden', 'true');
        stage.append(canvas);
        signal.addEventListener('abort', () => {
            canvas.remove();
        });
        const calm = window.matchMedia('(prefers-reduced-motion: reduce)');
        let timer: ReturnType<typeof setInterval> | undefined;
        const giveUp = () => {
            if (!signal.aborted) {
                story.dispatchEvent(new Event(PRINTS_EVENT));
            }
        };
        const start = async () => {
            const [{ runStory }] = await Promise.all([import('@/stage/story'), document.fonts.ready]);
            if (!signal.aborted) {
                runStory({ story, closing, canvas, playground, signal });
            }
        };
        const showPrints = () => {
            abort.abort();
            timer = runUnseen();
        };
        story.addEventListener(PRINTS_EVENT, showPrints, { signal });
        canvas.addEventListener('webglcontextlost', giveUp, { signal });
        calm.addEventListener('change', giveUp, { signal });
        void start().catch(giveUp);
        return () => {
            abort.abort();
            clearInterval(timer);
        };
    }, []);

    return <div ref={stageRef} className="story-stage" />;
};

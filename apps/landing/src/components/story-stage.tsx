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
    const canvasRef = useRef<HTMLCanvasElement>(null);

    useEffect(() => {
        const canvas = canvasRef.current;
        const story = canvas?.closest<HTMLElement>('.story');
        const closing = document.querySelector<HTMLElement>('.closing-machine');
        story?.toggleAttribute('data-ready', true);
        if (canvas === null || story === null || story === undefined || closing === null || 'still' in story.dataset) {
            const timer = runUnseen();
            return () => {
                clearInterval(timer);
            };
        }
        const abort = new AbortController();
        const { signal } = abort;
        let timer: ReturnType<typeof setInterval> | undefined;
        const start = async () => {
            const [{ runStory }] = await Promise.all([import('@/stage/story'), document.fonts.ready]);
            if ('still' in story.dataset) {
                giveUp();
            } else if (!signal.aborted) {
                runStory({ story, closing, canvas, playground, signal });
            }
        };
        const giveUp = () => {
            if (!signal.aborted) {
                abort.abort();
                story.dispatchEvent(new Event(PRINTS_EVENT));
                timer = runUnseen();
            }
        };
        canvas.addEventListener('webglcontextlost', giveUp, { signal });
        void start().catch(giveUp);
        return () => {
            abort.abort();
            clearInterval(timer);
        };
    }, []);

    return (
        <div className="story-stage">
            <canvas ref={canvasRef} aria-hidden="true" />
        </div>
    );
};

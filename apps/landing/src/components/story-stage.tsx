'use client';

import { useEffect, useRef, useState } from 'react';

import type { StoryControls } from '@/stage/story';

import { playground } from '@/lib/demo';

const STILL = '(prefers-reduced-motion: reduce)';

/** Keeps the queue moving for readers who see the printed scenes instead of the live one. */
const runUnseen = () => {
    playground.tick(performance.now() / 1000);
};

/** The live picture behind the story. Everything it needs is loaded after the page is readable. */
export const StoryStage = () => {
    const canvasRef = useRef<HTMLCanvasElement>(null);
    const controls = useRef<StoryControls>(null);
    const [isPaused, setIsPaused] = useState(false);

    useEffect(() => {
        const canvas = canvasRef.current;
        const story = canvas?.closest<HTMLElement>('.story');
        if (canvas === null || story === null || story === undefined || window.matchMedia(STILL).matches) {
            const timer = setInterval(runUnseen, 250);
            return () => {
                clearInterval(timer);
            };
        }
        const abort = new AbortController();
        const { signal } = abort;
        let timer: ReturnType<typeof setInterval> | undefined;
        const start = async () => {
            const [{ runStory }] = await Promise.all([import('@/stage/story'), document.fonts.ready]);
            if (!signal.aborted) {
                controls.current = runStory({ story, canvas, playground, signal });
            }
        };
        const giveUp = () => {
            if (!signal.aborted) {
                abort.abort();
                delete story.dataset.live;
                story.dataset.still = '';
                timer = setInterval(runUnseen, 250);
            }
        };
        canvas.addEventListener('webglcontextlost', giveUp, { signal });
        void start().catch(giveUp);
        return () => {
            abort.abort();
            clearInterval(timer);
        };
    }, []);

    const toggle = () => {
        controls.current?.pause(!isPaused);
        setIsPaused(!isPaused);
    };

    return (
        <>
            <div className="story-stage">
                <canvas ref={canvasRef} aria-hidden="true" />
            </div>
            <button type="button" className="story-pause" aria-pressed={isPaused} aria-label="Pause the animation" onClick={toggle}>
                <svg viewBox="0 0 16 16" className="size-4" fill="currentColor" aria-hidden="true">
                    <path d={isPaused ? 'M4 2.5v11l9-5.5z' : 'M3.5 2.5h3v11h-3zm6 0h3v11h-3z'} />
                </svg>
            </button>
        </>
    );
};

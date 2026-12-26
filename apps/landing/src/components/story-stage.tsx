'use client';

import { useEffect, useRef } from 'react';

import { playground } from '@/lib/demo';

const PULSE = 0.25;

/** Keeps the queue moving for readers who see the printed scenes instead of the live one. */
const runUnseen = () =>
    setInterval(() => {
        playground.tick(PULSE);
    }, PULSE * 1000);

/** The printed scenes are shorter than the live ones, so the reader is put back in their place. */
const showPrints = (story: HTMLElement, closing: HTMLElement) => {
    const sections = [...document.querySelectorAll('main section, footer')];
    const place =
        window.scrollY > 0 ? sections.findLast(section => section.getBoundingClientRect().top < window.innerHeight / 2) : undefined;
    delete story.dataset.live;
    delete story.dataset.wait;
    delete closing.dataset.live;
    story.dataset.still = '';
    place?.scrollIntoView({ behavior: 'instant' });
};

/** The live picture behind the story. Everything it needs is loaded after the page is readable. */
export const StoryStage = () => {
    const canvasRef = useRef<HTMLCanvasElement>(null);

    useEffect(() => {
        const canvas = canvasRef.current;
        const story = canvas?.closest<HTMLElement>('.story');
        const closing = document.querySelector<HTMLElement>('.closing-machine');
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
                showPrints(story, closing);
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

import { storyStep } from './story-clock';

import type { Gaze } from './gaze';

interface Page {
    readonly canvas: HTMLCanvasElement;
    readonly scenes: readonly Element[];
    readonly steps: readonly Element[];
}

/**
 * Tells the page where the picture is: whose words are due, which steps of a runner's life have happened by now, and
 * whether the picture is being cut.
 */
export const tellPage = ({ canvas, scenes, steps }: Page, { travel, words }: Gaze) => {
    const done = storyStep(travel.progress);
    scenes.forEach((scene, index) => {
        scene.toggleAttribute('data-now', words.isShown && index === words.scene);
    });
    steps.forEach((step, index) => {
        step.toggleAttribute('data-done', index <= done);
    });
    canvas.toggleAttribute('data-cut', travel.cut > 0);
};

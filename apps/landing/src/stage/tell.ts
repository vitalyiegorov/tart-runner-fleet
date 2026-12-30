import { isElsewhere } from './pace';
import { storyStep } from './story-clock';

import type { Travel } from './pace';

interface Page {
    readonly story: HTMLElement;
    readonly canvas: HTMLCanvasElement;
}

/**
 * Tells the page where the picture is: which steps of a runner's life have happened by now, whether the picture is being
 * cut, and whether it still shows another scene than the reader's, whose words then wait.
 */
export const tellPage = ({ story, canvas }: Page, steps: readonly Element[], travel: Travel) => {
    const done = storyStep(travel.progress);
    steps.forEach((step, index) => {
        step.toggleAttribute('data-done', index <= done);
    });
    canvas.toggleAttribute('data-cut', travel.cut > 0);
    story.toggleAttribute('data-elsewhere', isElsewhere(travel));
};

/** The two places the one live picture can hang: behind the story, and behind the last section. */
export interface Places {
    readonly story: HTMLElement;
    readonly closing: HTMLElement;
}

/** Asks the live picture to stand where the reader is, without having to get there. */
export const SETTLE_EVENT = 'settle';

export type Spot = 'story' | 'closing' | 'none';

export const isSeen = (element: HTMLElement): boolean => {
    const box = element.getBoundingClientRect();
    return box.bottom > 0 && box.top < window.innerHeight;
};

/** Where the reader could see the picture now. They are pages apart, so never at both. */
export const spotNow = ({ story, closing }: Places): Spot => {
    if (isSeen(story)) {
        return 'story';
    }
    return isSeen(closing) ? 'closing' : 'none';
};

/** Moves the canvas to where the reader is. The picture itself, and all it has loaded, goes along. */
export const hang = (canvas: HTMLCanvasElement, { story, closing }: Places, spot: Spot) => {
    const home = spot === 'closing' ? closing : story.querySelector('.story-stage');
    if (spot !== 'none' && home !== null && canvas.parentElement !== home) {
        home.append(canvas);
    }
};

/** The section the reader came for, or the one they have scrolled to by now. */
const findPlace = (): Element | undefined => {
    const target = document.querySelector(':target');
    const [visit] = performance.getEntriesByType('navigation');
    const isFresh = visit instanceof PerformanceNavigationTiming && visit.type === 'navigate';
    if (target !== null && isFresh && document.querySelector('.story[data-live]') === null) {
        return target;
    }
    const sections = [...document.querySelectorAll('main section')];
    return window.scrollY > 0 ? sections.findLast(section => section.getBoundingClientRect().top < window.innerHeight / 2) : undefined;
};

/** The live scenes are taller than the printed ones. Whichever takes over, the reader is put back in their place. */
export const keepPlace = (change: () => void) => {
    const place = findPlace();
    change();
    place?.scrollIntoView({ behavior: 'instant' });
};

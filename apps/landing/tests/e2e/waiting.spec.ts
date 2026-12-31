import { expect, test } from '@playwright/test';

import { HIDE_RENDERER, inTurn, openLiveUndrawn } from './live-page';

import type { Page } from '@playwright/test';

/** Opens the page with the live picture held back until the returned function is called. Lists the prints it asks for. */
const openWaiting = async (page: Page, hash = '') => {
    const prints = new Set<string>();
    page.on('request', request => {
        const [, print] = /stills\/(.+)\.avif/u.exec(request.url()) ?? [];
        if (print !== undefined) {
            prints.add(print);
        }
    });
    await page.addInitScript({
        content: `${HIDE_RENDERER}Object.defineProperty(document.fonts, 'ready', { value: new Promise(go => { addEventListener('go-live', go) }) });
WebGL2RenderingContext.prototype.drawElementsInstanced = () => {};`
    });
    await page.goto(`/${hash}`);
    await expect(page.locator('.story[data-ready]:not([data-still], [data-live])')).toHaveCount(1);
    const goLive = async () => {
        await page.evaluate(() => {
            window.dispatchEvent(new Event('go-live'));
        });
        await expect(page.locator('.story[data-live]')).toHaveCount(1);
    };
    return { prints, goLive };
};

const show = (page: Page, scene: string) =>
    page.locator(scene).evaluate(element => {
        element.scrollIntoView({ behavior: 'instant' });
    });

const boxesOf = (page: Page, scene: string) =>
    page.locator(`${scene} .scene-copy > *`).evaluateAll(parts =>
        parts.map(part => {
            const { x, y, width, height } = part.getBoundingClientRect();
            return [x, y, width, height];
        })
    );

const cueOf = (page: Page) => page.locator('.scroll-cue');

for (const scheme of ['light', 'dark'] as const) {
    test(`who scrolls before the live picture is ready sees the print of each scene (${scheme})`, async ({ page }) => {
        await page.emulateMedia({ colorScheme: scheme });
        const { prints, goLive } = await openWaiting(page);
        const time = scheme === 'light' ? 'day' : 'night';
        await expect(page.locator('.scene-hero .still')).toHaveCSS('opacity', '1');
        /* The next one is already on its way, and no other. */
        const early = ['hero', 'label'].map(name => `${name}-${time}`);
        await expect.poll(() => [...prints]).toEqual(early);

        await show(page, '#turn');
        await expect(page.locator('#turn .still')).toHaveCSS('opacity', '1');
        await expect(page.locator('.still:visible')).toHaveCount(1);
        const all = [...early, `turn-${time}`, `signal-${time}`];
        await expect.poll(() => [...prints]).toEqual(all);

        /* The live picture takes over in the scene the reader is in, and nothing moves. */
        await expect(page.locator('#turn .scene-copy')).toHaveCSS('opacity', '1');
        const before = await boxesOf(page, '#turn');
        await goLive();
        await expect(page.locator('.still:visible')).toHaveCount(0);
        await expect(page.locator('.story-stage canvas')).toHaveCSS('opacity', '1');
        expect(await boxesOf(page, '#turn')).toEqual(before);

        await show(page, '#keep');
        await expect(page.locator('#keep .scene-copy')).toHaveCSS('opacity', '1');
        expect([...prints]).toEqual(all);
    });
}

test('one print takes the place of the other: never both at once, and never none', async ({ page }) => {
    await openWaiting(page);
    await expect(page.locator('.scene-hero .still')).toHaveCSS('opacity', '1');
    const counts = await inTurn(['#label', '#top'], scene =>
        page.evaluate(
            to =>
                new Promise<number[]>(resolve => {
                    const seen = new Set<number>();
                    const print = document.querySelector(`${to} .still`) ?? document.body;
                    const look = () => {
                        const shown = [...document.querySelectorAll('.still')].map(still => getComputedStyle(still));
                        seen.add(
                            shown.filter(
                                ({ display, visibility, opacity }) =>
                                    display !== 'none' && visibility === 'visible' && Number(opacity) > 0.1
                            ).length
                        );
                        const { visibility, opacity } = getComputedStyle(print);
                        if (visibility === 'visible' && opacity === '1') {
                            resolve([...seen]);
                        } else {
                            requestAnimationFrame(look);
                        }
                    };
                    document.querySelector(to)?.scrollIntoView({ behavior: 'instant' });
                    requestAnimationFrame(look);
                }),
            scene
        )
    );
    expect(counts).toEqual([[1], [1]]);
});

test('fades run on a property of our own, because Safari freezes the others during a swipe', async ({ page }) => {
    await openWaiting(page);
    const faded = ['.story-stage canvas', '.scene-copy', '.still', '.scroll-cue'];
    const frozen = await page.evaluate(
        names =>
            names.filter(name =>
                [...document.querySelectorAll(`.story ${name}`)].some(part => {
                    const kinds = getComputedStyle(part).transitionProperty.split(', ');
                    return !kinds.includes('--ink') || kinds.includes('opacity') || kinds.includes('translate');
                })
            ),
        faded
    );
    expect(frozen).toEqual([]);
});

test('the live picture stands under the print from its first frame', async ({ page }) => {
    await openWaiting(page, '#turn');
    await expect(page.locator('#turn .still')).toHaveCSS('opacity', '1');
    /* Were both half there, the ground would shine through. */
    const under = await page.evaluate(
        () =>
            new Promise<string[]>(resolve => {
                const story = document.querySelector('.story');
                const watch = new MutationObserver(() => {
                    const [canvas, print] = [document.querySelector('.story-stage canvas'), document.querySelector('#turn .still')];
                    watch.disconnect();
                    if (canvas !== null && print !== null) {
                        const [live, printed] = [getComputedStyle(canvas), getComputedStyle(print)];
                        resolve([live.visibility, live.opacity, printed.display, printed.opacity]);
                    }
                });
                if (story !== null) {
                    watch.observe(story, { attributeFilter: ['data-live'] });
                }
                window.dispatchEvent(new Event('go-live'));
            })
    );
    expect(under).toEqual(['visible', '1', 'block', '1']);
    await expect(page.locator('.still:visible')).toHaveCount(0);
});

test.describe('the first scene says that the page scrolls', () => {
    test('until the first scroll, and not again', async ({ page }) => {
        await openLiveUndrawn(page);
        await expect(cueOf(page)).toBeVisible();
        await expect(cueOf(page)).toHaveAttribute('aria-hidden', 'true');
        await expect(cueOf(page)).toHaveCSS('pointer-events', 'none');
        await show(page, '#label');
        await expect(cueOf(page)).toBeHidden();
        await show(page, '#top');
        await expect(page.locator('.scene-hero .scene-copy')).toHaveCSS('opacity', '1');
        await expect(cueOf(page)).toBeHidden();
    });

    test('but not to a reader who arrives further down', async ({ page }) => {
        await openWaiting(page, '#turn');
        await expect(cueOf(page)).toBeHidden();
    });

    test('and stands still while the picture is paused', async ({ page }) => {
        await openLiveUndrawn(page);
        await expect(cueOf(page).locator('svg')).toHaveCSS('animation-name', 'cue-nod');
        await page.getByRole('button', { name: 'Pause the animation' }).click();
        await expect(cueOf(page).locator('svg')).toHaveCSS('animation-name', 'none');
    });

    test('never over the words, the buttons or the edge of the window', async ({ page }) => {
        await openLiveUndrawn(page);
        const sizes = [320, 390, 430, 768, 900, 1280, 1920].flatMap(width => [568, 672, 844, 1000].map(height => ({ width, height })));
        const tight = await inTurn(sizes, async size => {
            await page.setViewportSize(size);
            const room = await page.evaluate(() => {
                const cue = document.querySelector('.scroll-cue svg')?.getBoundingClientRect() ?? new DOMRect();
                const [left, right] = [cue.left - 60, cue.right];
                const parts = [...document.querySelectorAll('.scene-hero :is(h1, .scene-body, a)')].map(part =>
                    part.getBoundingClientRect()
                );
                const over = parts.filter(part => part.left < right + 16 && part.right > left - 16 && part.bottom > cue.top - 16);
                return cue.width === 0 ? null : { over: over.length, below: window.innerHeight - cue.bottom };
            });
            return room !== null && (room.over > 0 || room.below < 8) ? [`${size.width}×${size.height}`] : [];
        });
        expect(tight.flat()).toEqual([]);
    });
});

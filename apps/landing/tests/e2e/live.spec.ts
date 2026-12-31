import { AxeBuilder } from '@axe-core/playwright';
import { expect, test } from '@playwright/test';

import { HIDE_RENDERER, openLive, openLiveUndrawn } from './live-page';

import type { Page } from '@playwright/test';

const topOf = (page: Page, selector: string) => page.locator(selector).evaluate(element => Math.round(element.getBoundingClientRect().top));

test.use({ viewport: { width: 480, height: 640 }, deviceScaleFactor: 1 });

test('every scene can be read and reached while the picture is live', async ({ page }) => {
    await openLive(page);
    await expect(page.getByRole('heading', { level: 2 })).toHaveCount(await page.locator('h2').count());
    const { violations } = await new AxeBuilder({ page }).withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa']).analyze();
    expect(violations.map(({ id }) => id)).toEqual([]);

    await page.getByRole('link', { name: 'Try the scheduler' }).focus();
    await page.keyboard.press('Tab');
    await expect(page.locator('#label button:focus')).toBeInViewport();
    await expect(page.locator('#label .scene-copy')).toHaveCSS('opacity', '1');
});

test('stands where it will stay before the live picture arrives', async ({ page }) => {
    await page.addInitScript({ content: HIDE_RENDERER });
    const scripts = Promise.withResolvers<void>();
    await page.route(/\/_next\/.*\.js/u, async route => {
        await scripts.promise;
        await route.continue();
    });
    await page.goto('/', { waitUntil: 'commit' });
    const parts = [page.getByRole('heading', { level: 1 }), page.getByRole('link', { name: 'Try the scheduler' })];
    await expect(page.locator('.story:not([data-still])')).toHaveCount(1);
    await expect(page.locator('.scene-hero .still')).toBeVisible();
    await page.evaluate(async () => {
        await document.fonts.ready;
    });
    const before = await Promise.all(parts.map(part => part.boundingBox()));
    scripts.resolve();
    await expect(page.locator('.story[data-live]')).toHaveCount(1);
    expect(await Promise.all(parts.map(part => part.boundingBox()))).toEqual(before);
});

for (const [width, height] of [
    [1920, 641],
    [900, 600],
    [640, 370]
] as const) {
    test(`a window of ${width}×${height} shows every word below the header`, async ({ page }) => {
        await page.setViewportSize({ width, height });
        await openLive(page);
        const hidden = await page
            .locator('.scene [data-copy]')
            .evaluateAll(
                copies =>
                    copies.filter(
                        copy =>
                            !(copy instanceof HTMLElement) || copy.offsetTop < 72 || copy.offsetTop + copy.offsetHeight > window.innerHeight
                    ).length
            );
        expect(hidden).toBe(0);
    });
}

test('the page does not move sideways', async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 844 });
    await openLive(page);
    expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth)).toBe(0);
});

test('a window that becomes too short for the words gets the prints', async ({ page }) => {
    await openLive(page);
    await page.setViewportSize({ width: 480, height: 300 });
    await expect(page.locator('.story[data-still]')).toHaveCount(1);
});

test('the focus can move along the header without moving the page', async ({ page }) => {
    await openLive(page, '#queue');
    const before = await page.evaluate(() => Math.round(window.scrollY));
    expect(before).toBeGreaterThan(0);
    await page.getByRole('button', { name: 'Pause the animation' }).focus();
    await page.keyboard.press('Shift+Tab');
    await expect(page.getByRole('banner').locator(':focus')).toHaveCount(1);
    expect(await page.evaluate(() => window.scrollY)).toBe(before);
});

test('the page stays where it is when the window hands the focus back', async ({ page }) => {
    await openLive(page);
    await page.getByRole('link', { name: 'Try the scheduler' }).focus();
    await page.keyboard.press('Tab');
    await page.locator('#promises').evaluate(element => {
        element.scrollIntoView({ behavior: 'instant' });
    });
    await expect(page.locator('#label .scene-copy')).toHaveCSS('opacity', '0');
    await page.evaluate(() => {
        /* What a window does when another one is opened, and when the reader comes back to it. */
        document.hasFocus = () => false;
        document.activeElement?.dispatchEvent(new FocusEvent('focusout', { bubbles: true }));
        document.activeElement?.dispatchEvent(new FocusEvent('focusin', { bubbles: true }));
    });
    await expect(page.locator('#promises')).toBeInViewport();
    await expect(page.locator('#label button:focus')).not.toBeInViewport();
});

test('a control never takes the focus unseen', async ({ page }) => {
    await openLive(page);
    await page.getByRole('link', { name: 'View on GitHub' }).focus();
    await page.evaluate(() => {
        window.scrollTo({ top: 560, behavior: 'instant' });
    });
    await expect(page.locator('.scene-hero .scene-copy')).not.toHaveCSS('opacity', '1');
    await page.keyboard.press('Tab');
    await expect(page.getByRole('link', { name: 'Try the scheduler' })).toBeFocused();
    await expect(page.locator('.scene-hero .scene-copy')).toHaveCSS('opacity', '1');
});

test('a quick look at the next control and back ends where it began', async ({ page }) => {
    await openLiveUndrawn(page);
    const link = page.getByRole('link', { name: 'Try the scheduler' });
    const place = () => page.evaluate(() => Math.round(window.scrollY));
    await link.focus();
    await page.keyboard.press('Tab');
    expect(await place()).toBeGreaterThan(640);
    /* The picture has not even left the first scene. */
    await page.keyboard.press('Shift+Tab');
    await expect(link).toBeFocused();
    expect(await place()).toBe(0);
    await expect(page.locator('.scene-hero .scene-copy')).toHaveCSS('opacity', '1');

    /* Who stands a little further on, but still in this scene, is not moved. */
    await page.evaluate(() => {
        window.scrollTo({ top: 150, behavior: 'instant' });
    });
    const before = await place();
    await page.keyboard.press('Shift+Tab');
    await expect(page.getByRole('link', { name: 'View on GitHub' })).toBeFocused();
    expect(await place()).toBe(before);
});

test('a link that left with its words cannot take the focus before the page is ready for it', async ({ page }) => {
    await page.route(/\/_next\/.*\.js/u, () => {});
    await page.goto('/', { waitUntil: 'commit' });
    await page.getByRole('link', { name: 'Try the scheduler' }).focus();
    await page.locator('#turn').evaluate(element => {
        element.scrollIntoView({ behavior: 'instant' });
    });
    await expect(page.locator('.scene-hero .scene-copy')).toHaveCSS('opacity', '0');
    await expect(page.locator('.scene-hero .scene-copy')).toHaveCSS('visibility', 'hidden');
    await expect(page.locator('#turn .scene-copy')).toHaveCSS('visibility', 'visible');
});

test('a control does not take the focus unseen while the picture is still loading, nor the second time', async ({ page }) => {
    await page.addInitScript({
        content: `${HIDE_RENDERER}Object.defineProperty(document.fonts, 'ready', { value: new Promise(() => {}) });`
    });
    await page.goto('/');
    await expect(page.locator('.story[data-ready]:not([data-still], [data-live])')).toHaveCount(1);
    const words = page.locator('#label .scene-copy');
    /* A moment after the scripts are in, the keyboard can get to it. */
    await expect(words).toHaveCSS('visibility', 'visible');
    const scrollTo = (selector: string) =>
        page.locator(selector).evaluate(element => {
            element.scrollIntoView({ behavior: 'instant' });
        });
    await page.getByRole('link', { name: 'Try the scheduler' }).focus();
    await page.keyboard.press('Tab');
    await expect(words).toHaveCSS('opacity', '1');
    /* The printed hero leaves with its words. */
    await expect(page.locator('.scene-hero .still')).toHaveCSS('opacity', '0');

    const button = page.locator('#label button:focus');
    await button.evaluate((element: HTMLElement) => {
        element.blur();
    });
    await scrollTo('#turn');
    await expect(words).toHaveCSS('opacity', '0');
    await page.locator('#label').getByRole('button', { name: 'Less CPU' }).focus();
    await expect(words).toHaveCSS('opacity', '1');
});

test('the live queue runs, and the picture follows the reader to the last section and back', async ({ page }) => {
    await openLive(page, '#queue');
    await page.getByRole('button', { name: 'Queue this job' }).click();
    await expect(page.locator('.queue-gauges')).toContainText('12 of 12 CPUs', { timeout: 20_000 });
    const show = (selector: string) =>
        page.locator(selector).evaluate(element => {
            element.scrollIntoView({ behavior: 'instant' });
        });
    await show('.closing-machine');
    await expect(page.locator('.closing-machine canvas')).toHaveCount(1);
    await show('#queue');
    await expect(page.locator('.story-stage canvas')).toHaveCount(1);
});

test('a lost picture leaves the reader where they were', async ({ page }) => {
    await openLive(page, '#signal');
    await page.locator('.story-stage canvas').evaluate((canvas: HTMLCanvasElement) => {
        canvas.getContext('webgl2')?.getExtension('WEBGL_lose_context')?.loseContext();
    });
    await expect(page.locator('.story[data-still]')).toHaveCount(1);
    await expect(page.locator('#signal .still')).toBeInViewport();
    expect(await topOf(page, '#signal')).toBeLessThan(200);
});

test('a lost picture does not move a reader who is past the story', async ({ page }) => {
    await openLive(page);
    const guide = 'section[aria-labelledby="quick-start"]';
    await page.locator(guide).evaluate(element => {
        window.scrollTo({ top: element.getBoundingClientRect().top + window.scrollY + 200, behavior: 'instant' });
    });
    expect(await topOf(page, guide)).toBe(-200);
    await page.locator('canvas').evaluate((canvas: HTMLCanvasElement) => {
        canvas.getContext('webgl2')?.getExtension('WEBGL_lose_context')?.loseContext();
    });
    await expect(page.locator('.story[data-still]')).toHaveCount(1);
    expect(Math.abs((await topOf(page, guide)) + 200)).toBeLessThanOrEqual(1);
});

test('asks once more whether motion is welcome when its scripts arrive', async ({ page }) => {
    const delivery = Promise.withResolvers<void>();
    await page.addInitScript({ content: HIDE_RENDERER });
    await page.route(/\/_next\/.*\.js/u, async route => {
        await delivery.promise;
        await route.continue();
    });
    await page.goto('/', { waitUntil: 'commit' });
    await expect(page.locator('.story:not([data-still])')).toHaveCount(1);
    await page.emulateMedia({ reducedMotion: 'reduce' });
    delivery.resolve();
    await expect(page.locator('.story[data-ready]')).toHaveCount(1);
    await expect(page.locator('.story[data-still]')).toHaveCount(1, { timeout: 2000 });
});

test('gives way to the prints when the reader asks for less motion, and does not stay paused', async ({ page }) => {
    await openLive(page, '#queue');
    await page.getByRole('button', { name: 'Pause the animation' }).click();
    await page.emulateMedia({ reducedMotion: 'reduce' });
    await expect(page.locator('.story[data-still]')).toHaveCount(1);
    await expect(page.locator('html[data-paused], canvas')).toHaveCount(0);
});

test('a picture that is late gives way to prints with a queue that works', async ({ page }) => {
    await page.clock.install();
    await page.addInitScript({
        content: `${HIDE_RENDERER}Object.defineProperty(document.fonts, 'ready', { value: new Promise(() => {}) });`
    });
    await page.goto('/');
    await expect(page.locator('.story[data-ready]:not([data-still])')).toHaveCount(1);
    await page.clock.runFor(8000);
    await expect(page.locator('.story[data-still]')).toHaveCount(1);
    const jobs = page.locator('.queue-gauges');
    const before = await jobs.innerText();
    await page.getByRole('button', { name: 'Queue this job' }).click();
    await page.clock.runFor(2000);
    await expect(jobs).not.toHaveText(before);
});

test('a paused picture still follows the controls', async ({ page }) => {
    await openLive(page, '#label');
    await page.getByRole('button', { name: 'Pause the animation' }).click();
    const picture = async () => (await page.locator('.story-stage canvas').screenshot()).toString('base64');
    const settled = async () => {
        let shown = await picture();
        await expect
            .poll(async () => {
                const before = shown;
                shown = await picture();
                return shown === before;
            })
            .toBe(true);
        return shown;
    };
    const before = await settled();
    await page.locator('#label').getByRole('button', { name: 'Less CPU' }).click();
    await page.mouse.move(0, 0);
    await page.getByRole('button', { name: 'Pause the animation' }).focus();
    expect(await settled()).not.toBe(before);
});

test.describe('the words are held by the browser, not moved against the scroll', () => {
    /* Since 26.4 Safari fades what follows the scroll in another process, which can keep an old value for good. */
    test('nothing about them follows the scroll', async ({ page }) => {
        await openLive(page);
        const following = await page
            .locator('.story')
            .evaluate(story =>
                story
                    .getAnimations({ subtree: true })
                    .flatMap(({ timeline, effect }) =>
                        timeline instanceof ViewTimeline && effect instanceof KeyframeEffect ? [effect.target?.className] : []
                    )
            );
        expect(following).toEqual([]);
    });

    test('nothing clips what is held, or Safari would hold it a frame late', async ({ page }) => {
        await openLive(page);
        const clipping = await page.locator('.story :is(canvas, .scene-hold)').evaluateAll(held =>
            held.flatMap(element => {
                const around: string[] = [];
                for (let box = element.parentElement; box !== null; box = box.parentElement) {
                    if (getComputedStyle(box).overflow !== 'visible') {
                        around.push(box.className);
                    }
                }
                return around;
            })
        );
        expect(clipping).toEqual([]);
    });

    /* Safari paints its lower bar in the colour of whatever a sticky box carries past it, seen or not, and keeps it. */
    test('none of them enters from below', async ({ page }) => {
        await openLive(page);
        const topsAt = (selector: string) =>
            page.evaluate(
                at =>
                    new Promise<number[]>(resolve => {
                        document.querySelector(at)?.scrollIntoView({ behavior: 'instant' });
                        requestAnimationFrame(() => {
                            resolve([...document.querySelectorAll('.scene-hold')].map(hold => hold.getBoundingClientRect().top));
                        });
                    }),
                selector
            );
        const held = Array.from({ length: await page.locator('.scene').count() }, () => 0);
        expect(await topsAt('#top')).toEqual(held);
        expect(await topsAt('#turn')).toEqual(held);
        expect(await topsAt('#queue')).toEqual(held);
    });
});

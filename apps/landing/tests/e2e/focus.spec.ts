import { expect, test } from '@playwright/test';

import { HIDE_RENDERER, openLive, openLiveUndrawn } from './live-page';

import type { Page } from '@playwright/test';

test.use({ viewport: { width: 480, height: 640 }, deviceScaleFactor: 1 });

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

/** Jumps on by so much and goes to the next control at once, before the picture has followed. */
const jumpAndTab = async (page: Page, by: number) => {
    await page.evaluate(top => {
        window.scrollBy({ top, behavior: 'instant' });
    }, by);
    await page.keyboard.press('Tab');
};

/** How well the words around the focus can be read once the picture has had the time to follow the page. */
const readFocus = (page: Page) =>
    page.evaluate(
        () =>
            new Promise<string>(resolve => {
                setTimeout(() => {
                    const words = document.activeElement?.closest('.scene-copy');
                    resolve(words instanceof Element ? getComputedStyle(words).opacity : 'no words');
                }, 2500);
            })
    );

test('the words of the hero stay when the focus moves on in them right after a jump', async ({ page }) => {
    await openLiveUndrawn(page);
    await page.getByRole('link', { name: 'View on GitHub' }).focus();
    await jumpAndTab(page, 500);
    await expect(page.getByRole('link', { name: 'Try the scheduler' })).toBeFocused();
    expect(await readFocus(page)).toBe('1');
});

test('the words of the label stay when the focus moves on in them more than half of the way to the next scene', async ({ page }) => {
    await openLiveUndrawn(page);
    await page.getByRole('link', { name: 'Try the scheduler' }).focus();
    await page.keyboard.press('Tab');
    expect(await readFocus(page)).toBe('1');
    await jumpAndTab(page, 560);
    await expect(page.locator('#label button:focus')).toHaveCount(1);
    expect(await readFocus(page)).toBe('1');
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

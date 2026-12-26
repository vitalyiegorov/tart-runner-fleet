import { AxeBuilder } from '@axe-core/playwright';
import { expect, test } from '@playwright/test';

import type { Page } from '@playwright/test';

const HIDE_RENDERER = `const { getExtension } = WebGL2RenderingContext.prototype;
WebGL2RenderingContext.prototype.getExtension = function (name) {
    return name === 'WEBGL_debug_renderer_info' ? null : getExtension.call(this, name);
};`;

/** The page declines a software renderer. Here it is the only one there is, so it keeps quiet about itself. */
const openLive = async (page: Page, hash = '') => {
    await page.addInitScript({ content: HIDE_RENDERER });
    await page.goto(`/${hash}`);
    await expect(page.locator('.story[data-live]')).toHaveCount(1);
};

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

test('the focus can move along the header without moving the page', async ({ page }) => {
    await openLive(page, '#queue');
    const before = await page.evaluate(() => window.scrollY);
    expect(before).toBeGreaterThan(0);
    await page.getByRole('button', { name: 'Pause the animation' }).focus();
    await page.keyboard.press('Shift+Tab');
    await expect(page.getByRole('banner').locator(':focus')).toHaveCount(1);
    expect(await page.evaluate(() => window.scrollY)).toBe(before);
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

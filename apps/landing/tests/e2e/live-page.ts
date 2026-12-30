import { expect } from '@playwright/test';

import type { Page } from '@playwright/test';

export const HIDE_RENDERER = `const { getExtension } = WebGL2RenderingContext.prototype;
WebGL2RenderingContext.prototype.getExtension = function (name) {
    return name === 'WEBGL_debug_renderer_info' ? null : getExtension.call(this, name);
};`;

/** The page declines a software renderer. Here it is the only one there is, so it keeps quiet about itself. */
export const openLive = async (page: Page, hash = '') => {
    await page.addInitScript({ content: HIDE_RENDERER });
    await page.goto(`/${hash}`);
    await expect(page.locator('.story[data-live]')).toHaveCount(1);
};

/** For tests about words and scrolling: drawing every picture without a GPU takes longer than a test may. */
export const openLiveUndrawn = async (page: Page) => {
    await page.addInitScript(() => {
        WebGL2RenderingContext.prototype.drawElementsInstanced = () => {};
    });
    await openLive(page);
};

/** One after the other. */
export const inTurn = <Item, Result>(items: readonly Item[], act: (item: Item) => Promise<Result>) =>
    items.reduce<Promise<Result[]>>(async (before, item) => [...(await before), await act(item)], Promise.resolve([]));

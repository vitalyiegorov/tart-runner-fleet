import { createServer } from 'node:http';

import { expect, test } from '@playwright/test';

import { progressAt } from '../../src/stage/measure';
import { restAt } from '../../src/stage/pace';
import { wordsAt } from '../../src/stage/words';

import { inTurn, openLiveUndrawn } from './live-page';

import type { Page } from '@playwright/test';

test.use({ viewport: { width: 480, height: 640 }, deviceScaleFactor: 1 });

/* Rests on either side of the places where the words change, in parts of the way to the next scene. */
const ON_A_WAY = [0.2, 0.37, 0.5, 0.65];

interface Stop {
    readonly top: number;
    /** The scene whose words are due there. */
    readonly due: number;
}

/** Stops there and says what is wrong: two texts at once on the way, or not exactly the one that is due in the end. */
const stopAt = (page: Page, stop: Stop) =>
    page.evaluate(
        ({ top: place, due }) =>
            new Promise<string[]>(resolve => {
                const copies = [...document.querySelectorAll('.scene-copy')];
                const found: string[] = [];
                let frames = 0;
                const look = () => {
                    const read = copies.map(copy => Number(getComputedStyle(copy).opacity));
                    frames += 1;
                    /* All of it ends by itself, without another scroll: the picture arrives, then the words fade in. */
                    const isOnItsWay = copies[due]?.closest('[data-now]') === null;
                    if (frames <= 3 || isOnItsWay || document.getAnimations().some(change => change instanceof CSSTransition)) {
                        if (frames > 3 && read.filter(opacity => opacity > 0).length > 1) {
                            found.push(`${place}, changing: ${read.join(' ')}`);
                        }
                        requestAnimationFrame(look);
                        return;
                    }
                    if (read.some((opacity, index) => opacity !== (index === due ? 1 : 0))) {
                        found.push(`${place}, at rest: ${read.join(' ')}`);
                    }
                    resolve(found);
                };
                window.scrollTo({ top: place, behavior: 'instant' });
                requestAnimationFrame(look);
            }),
        stop
    );

/** Where the page comes to rest after `act`. */
const restAfter = async (page: Page, act: () => Promise<unknown>) => {
    /* The page listens before anything happens to it. */
    const next = await page.evaluateHandle(() => ({
        rest: new Promise<number>(resolve => {
            const end = () => {
                resolve(Math.round(window.scrollY));
            };
            document.addEventListener('scrollend', end, { once: true });
        })
    }));
    await act();
    return next.evaluate(({ rest }) => rest);
};

/** Moves the page by `distance` with a finger that takes `frames` for it; returns where it comes to rest. */
const swipe = async (page: Page, distance: number, frames = 6) => {
    const finger = await page.context().newCDPSession(page);
    const from = distance > 0 ? 600 : 100;
    return restAfter(page, async () => {
        /* Says itself when it happened: a busy machine would make a slow push of it. */
        const start = Date.now() / 1000;
        const touch = (type: 'touchStart' | 'touchMove' | 'touchEnd', step: number) =>
            finger.send('Input.dispatchTouchEvent', {
                type,
                touchPoints: type === 'touchEnd' ? [] : [{ x: 100, y: from - (distance * step) / 6 }],
                timestamp: start + (step * frames * 0.016) / 6
            });
        await touch('touchStart', 0);
        await inTurn([1, 2, 3, 4, 5, 6], step => touch('touchMove', step));
        await touch('touchEnd', 6);
    });
};

const topsOf = (page: Page, marks: string) =>
    page.locator(marks).evaluateAll(all => all.map(mark => Math.round(mark.getBoundingClientRect().top + window.scrollY)));

test('at every resting place exactly one scene can be read, on the way down and back', async ({ page }) => {
    /* Fifty places, and the words change at some of them. */
    test.slow();
    await openLiveUndrawn(page);
    const rests = await topsOf(page, '.scene-rest');
    const places = rests.slice(1).flatMap((to, index) => ON_A_WAY.map(part => Math.round(to + (part - 1) * (to - (rests[index] ?? 0)))));
    /* On a touch screen the page itself moves on to the nearest scene. */
    const landed = await page.evaluate(tops => {
        const ends = tops.map(top => {
            window.scrollTo({ top, behavior: 'instant' });
            return window.scrollY;
        });
        window.scrollTo({ top: 0, behavior: 'instant' });
        return ends;
    }, places);
    const stopsOn = (way: number) => landed.map((top): Stop => ({ top, due: wordsAt(restAt(progressAt(rests, top), way)).scene }));
    const wrong = await inTurn([...stopsOn(1), ...stopsOn(-1).toReversed()], stop => stopAt(page, stop));
    expect(wrong.flat()).toEqual([]);
});

test.describe('with a finger', () => {
    test.use({ hasTouch: true, isMobile: true });

    test('scenes stand close enough for a slow finger, and everything after them is one place', async ({ page }) => {
        await openLiveUndrawn(page);
        const rests = await topsOf(page, '.scene-rest');
        const [sheet] = await topsOf(page, '.sheet');
        const ways = rests.slice(1).map((rest, index) => rest - (rests[index] ?? 0));
        expect(Math.max(...ways)).toBeLessThan(640 * 1.15);
        const [start, end, bottom] = await page.evaluate(() => {
            const { top, height } = getComputedStyle(document.body, '::after');
            const first = Number(top.replace('px', ''));
            const last = first + Number(height.replace('px', ''));
            return [Math.round(first), Math.round(last), document.documentElement.scrollHeight];
        });
        expect([start, end]).toEqual([sheet, bottom]);
        expect(await page.locator('.closing').evaluate(part => getComputedStyle(part, '::after').scrollSnapAlign)).toBe('end');
        /* Two thirds of the window, in more than a second. */
        expect(await swipe(page, 430, 80)).toBe(rests[1]);
    });

    test('a swipe ends at a scene, and the page after the story rests anywhere', async ({ page }) => {
        /* Each swipe has to run out. */
        test.slow();
        await openLiveUndrawn(page);
        const [, ...rests] = await topsOf(page, '.scene-rest');
        const [sheet = 0] = await topsOf(page, '.sheet');
        const goTo = (place: number) =>
            restAfter(page, () =>
                page.evaluate(top => {
                    window.scrollTo({ top, behavior: 'instant' });
                }, place)
            );
        /* Not always the next one: a very busy Chromium may pass it. Safari does not. */
        expect(rests).toContain(await swipe(page, 450));

        await goTo(sheet);
        const inside = await swipe(page, 200);
        expect(inside).toBeGreaterThan(sheet + 100);
        expect(await swipe(page, 200)).toBeGreaterThan(inside + 100);

        await goTo(sheet);
        expect(rests).toContain(await swipe(page, -450));
    });
});

/** Long enough for the browser to lay out and paint what it has, and to snap to it. */
const settle = (page: Page) =>
    page.evaluate(
        () =>
            new Promise<void>(resolve => {
                setTimeout(resolve, 200);
            })
    );

test.describe('while the page still arrives', () => {
    test.use({ hasTouch: true, isMobile: true });

    test('it opens at the top, wherever the line stops for a moment', async ({ page, request, baseURL }) => {
        /* From another address the scripts do not load, and the page has to stand right without them. */
        const html = (await (await request.get('/')).text())
            .replaceAll(/<script[^>]* src=.*?<\/script>/gu, '')
            .replace('<head>', `<head><base href="${baseURL ?? ''}/">`);
        const [start = '', ...others] = html.split(/(?=<[a-z]+ class="scene-rest")/u);
        expect(others.length).toBeGreaterThan(5);
        /* The first scene has begun, and the only place to rest is the one after the story. */
        const { promise: rest, resolve: sendRest } = Promise.withResolvers<string>();
        const server = createServer((_, response) => {
            response.writeHead(200, { 'content-type': 'text/html; charset=utf-8' });
            response.write(start);
            void rest.then(end => response.end(end));
        });
        await new Promise<void>(resolve => {
            server.listen(0, '127.0.0.1', resolve);
        });
        const address = server.address();
        const port = typeof address === 'object' ? address?.port : undefined;
        await page.goto(`http://127.0.0.1:${port ?? 0}`, { waitUntil: 'commit' });
        await expect(page.locator('.scene-hero')).toHaveCSS('position', 'static');
        await settle(page);
        sendRest(others.join(''));
        await expect(page.locator('.closing')).toBeAttached();
        await settle(page);
        expect(await page.evaluate(() => window.scrollY)).toBe(0);
        server.close();
    });
});

test.describe('with a wheel', () => {
    test.use({ hasTouch: false, isMobile: false });

    test('one notch is never pulled back', async ({ page }) => {
        await openLiveUndrawn(page);
        await page.mouse.move(240, 300);
        const notch = (distance: number) => restAfter(page, () => page.mouse.wheel(0, distance));
        expect(await inTurn([100, 100, 100, -100], notch)).toEqual([100, 200, 300, 200]);
    });

    test('nor is a quick turn of it', async ({ page }) => {
        await openLiveUndrawn(page);
        await page.mouse.move(240, 300);
        const turn = (distance: number) =>
            inTurn([1, 2, 3], async () => {
                await page.mouse.wheel(0, distance);
                /* Nearer to each other, four of them would fit into the time in which `lib/swipe.ts` counts them. */
                await page.waitForTimeout(40);
            });
        const place = () => page.evaluate(() => Math.round(window.scrollY));
        await turn(100);
        await page.waitForTimeout(400);
        expect(await place()).toBe(300);
        await turn(100);
        await turn(-100);
        await page.waitForTimeout(600);
        expect(await place()).toBe(300);
    });
});

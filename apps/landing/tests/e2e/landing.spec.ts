import { readFile } from 'node:fs/promises';
import { join } from 'node:path';

import { AxeBuilder } from '@axe-core/playwright';
import { expect, test } from '@playwright/test';

const brandDir = join(import.meta.dirname, '../../../../assets/brand');
const repository = 'https://github.com/vitalyiegorov/tart-runner-fleet';

for (const colorScheme of ['dark', 'light'] as const) {
    test.describe(`${colorScheme} scheme`, () => {
        test.use({ colorScheme, reducedMotion: 'reduce' });

        test('has no serious or critical accessibility violations', async ({ page }) => {
            await page.goto('/');
            const { violations } = await new AxeBuilder({ page })
                .withTags(['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa', 'best-practice'])
                .analyze();
            const blocking = violations.filter(violation => violation.impact === 'serious' || violation.impact === 'critical');
            expect(blocking.map(({ id, nodes }) => `${id}: ${nodes.map(node => node.target.join(' ')).join(', ')}`)).toEqual([]);
        });
    });
}

test('renders the page structure without errors or horizontal overflow', async ({ page }) => {
    const errors: string[] = [];
    page.on('pageerror', error => errors.push(error.message));
    page.on('console', message => {
        if (message.type() === 'error') {
            errors.push(message.text());
        }
    });

    const response = await page.goto('/');
    expect(response?.status()).toBe(200);
    await expect(page).toHaveTitle(/Unyoke/u);
    await expect(page.getByRole('heading', { level: 1 })).toHaveText('CI/CD, on your own terms.');
    await expect(page.getByRole('banner')).toBeVisible();
    await expect(page.getByRole('main')).toBeVisible();
    await expect(page.getByRole('contentinfo')).toBeVisible();
    const sections = ['label', 'throwaway', 'turn', 'signal', 'keep', 'queue', 'promises', 'trade', 'quick-start'];
    await Promise.all(sections.map(id => expect(page.locator(`section[aria-labelledby^="${id}"] h2`)).toHaveCount(1)));
    await expect(page.getByRole('link', { name: 'View on GitHub' })).toHaveAttribute('href', repository);
    await expect(page.getByRole('banner').getByRole('link', { name: 'Docs' })).toHaveAttribute('href', `${repository}#readme`);

    const overflow = await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth);
    expect(overflow).toBeLessThanOrEqual(0);
    expect(errors).toEqual([]);
});

test('leads to the donation page for Ukraine from the first screen and from the end', async ({ page }) => {
    await page.goto('/');
    const badge = page.getByRole('link', { name: /^Stand with Ukraine.*new tab$/u });
    const button = page.getByRole('region', { name: 'russia must lose. Ukraine must win.' }).getByRole('link', { name: /new tab$/u });
    await Promise.all(
        [badge, button].map(async link => {
            await expect(link).toHaveAttribute('href', 'https://savelife.in.ua/en/donate-en/');
            await expect(link).toHaveAttribute('target', '_blank');
            await expect(link).toHaveAttribute('rel', 'noopener noreferrer');
        })
    );
    await expect(badge).toBeInViewport({ ratio: 1 });
    await page.locator('#label .scene-rest').evaluate(element => {
        element.scrollIntoView({ behavior: 'instant' });
    });
    await expect(badge).not.toBeInViewport();
});

test('keeps the inline brand drawing identical to the shipped SVG', async ({ page, request }) => {
    const mark = await readFile(join(brandDir, 'logo-mark.svg'), 'utf8');
    const markPath = /\sd="([^"]+)"/u.exec(mark)?.[1];
    expect(markPath).toBeTruthy();

    await page.goto('/');
    const rendered = await page
        .locator('header [data-brand="lockup"] path:first-child')
        .evaluateAll(paths => paths.map(path => path.getAttribute('d')).join(' '));
    expect(rendered).toBe(markPath);

    const icon = await request.get('/icon.svg');
    expect(icon.ok()).toBe(true);
    expect(await icon.text()).toBe(mark);
});

test('serves metadata routes', async ({ page, request }) => {
    await page.goto('/');
    await expect(page.locator('link[rel="canonical"]')).toHaveAttribute('href', 'https://unyoke.dev');
    await expect(page.locator('meta[property="og:image"]')).toHaveAttribute('content', /\/opengraph-image/u);

    const routes = [
        ['/opengraph-image', 'image/png'],
        ['/twitter-image', 'image/png'],
        ['/apple-icon', 'image/png'],
        ['/robots.txt', 'text/plain'],
        ['/sitemap.xml', 'application/xml'],
        ['/manifest.webmanifest', 'application/manifest+json']
    ] as const;
    const responses = await Promise.all(routes.map(([path]) => request.get(path)));
    responses.forEach((response, index) => {
        const [path, type] = routes[index] ?? ['', ''];
        expect(response.status(), path).toBe(200);
        expect(response.headers()['content-type'], path).toContain(type);
    });
    expect(await (await request.get('/robots.txt')).text()).toContain('Sitemap: https://unyoke.dev/sitemap.xml');
});

test('is keyboard navigable from the skip link', async ({ page }) => {
    await page.goto('/');
    await page.keyboard.press('Tab');
    const skip = page.getByRole('link', { name: 'Skip to content' });
    await expect(skip).toBeFocused();
    await expect(skip).toBeVisible();
    await page.keyboard.press('Enter');
    await expect(page).toHaveURL(/#main$/u);
});

test('puts the printed scenes back when its scripts never arrive', async ({ page }) => {
    await page.clock.install();
    await page.route(/\/_next\/.*\.js/u, route => route.abort());
    await page.goto('/#turn');
    await expect(page.locator('.story:not([data-still])')).toHaveCount(1);
    await page.clock.fastForward(8000);
    await expect(page.locator('.story[data-still]')).toHaveCount(1);
    await expect(page.locator('#turn .still')).toBeInViewport();
    await expect(page.locator('button:visible')).toHaveCount(0);
});

test.describe('the story', () => {
    test('is live on a GPU and printed without one, never both', async ({ page }) => {
        await page.goto('/');
        const story = page.locator('.story');
        await expect(page.locator('.story[data-live], .story[data-still]')).toHaveCount(1);
        const isPrinted = await page.evaluate(() => {
            const gl = document.createElement('canvas').getContext('webgl2');
            const info = gl?.getExtension('WEBGL_debug_renderer_info');
            const renderer = info ? String(gl?.getParameter(info.UNMASKED_RENDERER_WEBGL)) : '';
            return gl === null || /swiftshader|llvmpipe|softpipe|basic render/iu.test(renderer);
        });
        const pause = page.getByRole('button', { name: 'Pause the animation' });
        if (isPrinted) {
            await expect(story).toHaveAttribute('data-still', '');
            await expect(page.locator('.still').first()).toBeVisible();
            await expect(pause).toBeHidden();
        } else {
            await expect(story).toHaveAttribute('data-live', '');
            await expect(page.locator('.still').first()).toBeHidden();
            await pause.click();
            await expect(pause).toHaveAttribute('aria-pressed', 'true');
        }
    });

    test('runs a job the reader adds and holds everything when the host goes quiet', async ({ page }) => {
        await page.goto('/#queue');
        const demo = page.locator('.queue');
        const taken = demo.locator('.queue-gauges');
        await expect(taken).toContainText('4 of 12 CPUs', { timeout: 15_000 });
        await demo.getByRole('button', { name: 'Less CPU' }).click({ clickCount: 3 });
        await demo.getByRole('button', { name: 'Less GiB' }).click({ clickCount: 3 });
        await expect(demo.getByText('trf-linux-arm64-2x4')).toBeVisible();
        const signal = demo.getByRole('switch', { name: 'Host signal' });
        await signal.click();
        await demo.getByRole('button', { name: 'Queue this job' }).click();
        await expect(demo.locator('.queue-status')).toContainText('nothing new starts and nothing else is deleted');
        await expect(taken).toContainText('4 of 12 CPUs');
        await signal.click();
        await expect(taken).toContainText('6 of 12 CPUs');
    });

    test('carries the size the reader sets to the queue and to the line they copy', async ({ page, context, browserName }) => {
        test.skip(browserName !== 'chromium', 'Only Chromium lets a test read the clipboard');
        await context.grantPermissions(['clipboard-read', 'clipboard-write']);
        await page.goto('/#label');
        const label = page.locator('#label');
        await label.getByRole('button', { name: 'Less CPU' }).click();
        await label.getByRole('button', { name: 'Less GiB' }).click();
        await expect(page.locator('.runs-on-label', { hasText: 'trf-linux-arm64-6x12' })).toHaveCount(3);
        await page.getByRole('button', { name: 'Copy your line' }).click();
        await expect(page.getByRole('button', { name: 'Copied your line' })).toBeVisible();
        const copied = await page.evaluate(() => navigator.clipboard.readText());
        expect(copied).toBe('runs-on: [self-hosted, linux-tiered, trf-linux-arm64-6x12]');
        await page.evaluate(() => {
            navigator.clipboard.writeText = () => Promise.reject(new Error('refused'));
        });
        await page.getByRole('button', { name: 'Copied your line' }).click();
        await expect(page.getByRole('button', { name: 'Couldn’t copy your line' })).toBeVisible();
        await expect(page.getByText('Select the line and copy it by hand.')).toHaveCount(1);
    });

    test('prints only the box the reader set, as a net to fold', async ({ page }) => {
        await page.goto('/#label');
        await page.locator('#label').getByRole('button', { name: 'Less CPU' }).click();
        const net = page.locator('.cut-out');
        await expect(net).toBeHidden();
        await page.emulateMedia({ media: 'print', colorScheme: 'dark' });
        await expect(page.locator('html')).toHaveCSS('background-color', 'rgb(255, 255, 255)');
        await expect(net.getByText('6×16', { exact: true })).toBeVisible();
        await expect(net.getByText('trf-linux-arm64-6x16')).toHaveCount(2);
        await expect(page.getByRole('main')).toBeHidden();
        await expect(page.getByRole('banner')).toBeHidden();
    });
});

for (const hash of ['label', 'queue', 'promises', 'quick-start']) {
    test(`a link to #${hash} lands on it`, async ({ page }) => {
        await page.goto(`/#${hash}`);
        await expect(page.locator('.story[data-live], .story[data-still]')).toHaveCount(1);
        const heading = page
            .locator(`#${hash}`)
            .getByRole('heading', { level: 2 })
            .or(page.locator(`h2#${hash}`));
        await expect(heading).toBeInViewport({ ratio: 1 });
    });
}

test('what lies beyond the page has the colour of its nearest end', async ({ page }) => {
    await page.goto('/');
    const [body, closing] = [page.locator('body'), page.locator('.closing')];
    const colour = (part: typeof body) => part.evaluate(element => getComputedStyle(element).backgroundColor);
    const [ground, green] = [await colour(page.locator('.sheet')), await colour(closing)];
    await expect(body).toHaveCSS('background-color', ground);
    await closing.evaluate(element => {
        element.scrollIntoView({ behavior: 'instant' });
    });
    await expect(body).toHaveCSS('background-color', green);
    await page.emulateMedia({ media: 'print' });
    await expect(body).toHaveCSS('background-color', 'rgb(255, 255, 255)');
});

test('the light switch flips the room and remembers it', async ({ page }) => {
    await page.emulateMedia({ colorScheme: 'light' });
    await page.goto('/');
    const ground = () => page.evaluate(() => getComputedStyle(document.body).backgroundColor);
    expect(await ground()).toBe('rgb(233, 240, 236)');
    await page.getByRole('button', { name: /^Night/u }).click();
    expect(await ground()).toBe('rgb(10, 21, 21)');
    await page.reload();
    expect(await ground()).toBe('rgb(10, 21, 21)');
    await expect(page.locator('meta[name="theme-color"]').last()).toHaveAttribute('content', '#0a1515');
});

test('reduced motion shows printed scenes and a queue that still works', async ({ page }) => {
    await page.emulateMedia({ reducedMotion: 'reduce' });
    await page.goto('/');
    await expect(page.locator('.story')).toHaveAttribute('data-still', '');
    await expect(page.locator('.still').first()).toBeVisible();
    await page.getByRole('button', { name: 'Queue this job' }).click();
    await expect(page.locator('.queue-gauges')).toContainText('12 of 12 CPUs', { timeout: 15_000 });
});

test.describe('without JavaScript', () => {
    test.use({ javaScriptEnabled: false });

    test('shows every scene as a still', async ({ page }) => {
        await page.goto('/');
        await expect(page.getByRole('heading', { level: 1 })).toBeVisible();
        await expect(page.locator('.still')).toHaveCount(7);
        await expect(page.locator('.still').last()).toBeVisible();
        await expect(page.locator('button:visible')).toHaveCount(0);
    });
});

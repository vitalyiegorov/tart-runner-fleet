import { expect, test } from '@playwright/test';

import { judgeGlide } from '../../src/lib/swipe';

/* Three scenes, one and a half windows apart. */
const HEIGHT = 1000;
const RESTS = [0, 1500, 3000];
const judge = (glide: number, from: number) =>
    judgeGlide(
        glide,
        RESTS.map(rest => rest - from),
        HEIGHT
    );

test.describe('a page let go on a trackpad', () => {
    test('ends at the next scene when it would pass it, or get more than half way there', () => {
        expect([judge(1800, 0), judge(1200, 0), judge(-1800, 3000), judge(-1200, 3000)]).toEqual(['catch', 'catch', 'catch', 'catch']);
    });

    test('is left alone when it would get less far, and after a notch of a wheel anywhere', () => {
        expect([judge(700, 0), judge(-700, 3000)]).toEqual(['leave', 'leave']);
        expect([0, 700, 1400, 1500, 2900].flatMap(from => [judge(330, from), judge(-330, from)])).not.toContain('catch');
    });

    test('goes on to the scene after the one it has as good as reached', () => {
        expect([judge(1400, 1350), judge(-1400, 1650)]).toEqual(['leave', 'leave']);
        expect([judge(1400, 1510), judge(-1400, 1490)]).toEqual(['catch', 'catch']);
    });

    test('runs free where no scene is left', () => {
        expect([judge(700, 3000), judge(-700, 0), judge(2000, 4000)]).toEqual(['let go', 'let go', 'let go']);
        expect([judge(-700, 4000), judge(-1200, 4000)]).toEqual(['leave', 'catch']);
    });
});

import { readFile } from 'node:fs/promises';
import { join } from 'node:path';

import { ImageResponse } from 'next/og';

import { MARK_BAR, MARK_U, WORDMARK } from '@/components/brand';
import { site } from '@/lib/site';

export const ogSize = { width: 1200, height: 630 };
export const ogAlt = `${site.name}: ${site.tagline}`;

const font = (file: string) => readFile(join(process.cwd(), 'node_modules/geist/dist/fonts/geist-sans', file));

/** The social card: the opening scene at night, with the lockup and tagline beside it. */
export const renderOgImage = async () => {
    const [semibold, regular, ground] = await Promise.all([
        font('Geist-SemiBold.ttf'),
        font('Geist-Regular.ttf'),
        readFile(join(process.cwd(), 'src/lib/og-ground.jpg'), 'base64')
    ]);
    return new ImageResponse(
        <div
            style={{
                width: '100%',
                height: '100%',
                display: 'flex',
                flexDirection: 'column',
                justifyContent: 'space-between',
                padding: 64,
                backgroundImage: `url(data:image/jpeg;base64,${ground})`,
                backgroundSize: '1200px 630px',
                color: '#f3f8f5',
                fontFamily: 'Geist'
            }}
        >
            <svg width="280" height="70" viewBox="0 0 352 88">
                <path transform="translate(4 12)" fill="#52d6b3" d={`${MARK_U} ${MARK_BAR}`} />
                <path
                    transform="translate(96 12)"
                    fill="none"
                    stroke="#f3f8f5"
                    strokeWidth="6"
                    strokeLinecap="round"
                    strokeLinejoin="round"
                    d={WORDMARK}
                />
            </svg>
            <div style={{ display: 'flex', flexDirection: 'column', gap: 20 }}>
                <div style={{ fontSize: 76, fontWeight: 600, letterSpacing: -4, lineHeight: 0.98, maxWidth: 420 }}>{site.tagline}</div>
                <div style={{ fontSize: 28, fontWeight: 400, color: '#c4d8d1', maxWidth: 380, lineHeight: 1.35 }}>
                    GitHub Actions on Macs and Linux machines you own.
                </div>
            </div>
        </div>,
        {
            ...ogSize,
            fonts: [
                { name: 'Geist', data: semibold, weight: 600, style: 'normal' },
                { name: 'Geist', data: regular, weight: 400, style: 'normal' }
            ]
        }
    );
};

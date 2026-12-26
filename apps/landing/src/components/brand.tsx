import { MARK_BAR, MARK_U, WORDMARK } from '@/lib/brand';

export const Lockup = ({ className }: { className?: string }) => (
    <svg viewBox="0 0 352 88" className={className} role="img" aria-label="Unyoke" data-brand="lockup">
        <path transform="translate(4 12)" fill="var(--accent)" d={`${MARK_U} ${MARK_BAR}`} />
        <path
            transform="translate(96 12)"
            fill="none"
            stroke="var(--fg)"
            strokeWidth="6"
            strokeLinecap="round"
            strokeLinejoin="round"
            d={WORDMARK}
        />
    </svg>
);

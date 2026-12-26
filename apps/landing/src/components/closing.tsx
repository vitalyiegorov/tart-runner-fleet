import { MARK_BAR, MARK_U } from '@/components/brand';
import { GitHubIcon } from '@/components/icons';
import { repoFile, site } from '@/lib/site';

const links = [
    { label: 'AGPL-3.0 licence', href: repoFile('LICENSE') },
    { label: 'Commercial licences', href: site.owner },
    { label: 'Contributing', href: repoFile('CONTRIBUTING.md') },
    { label: 'CLA', href: repoFile('CLA.md') }
];

/** The last sheet: the mark at full size, its bar lifting off as the page ends. */
export const Closing = () => (
    <footer className="closing">
        <div className="sheet-wrap closing-grid">
            <div>
                <h2 className="sheet-title max-w-[9ch]">Unyoke your builds.</h2>
                <p className="mt-6 max-w-md text-lg leading-relaxed text-pretty">
                    Open source under AGPL-3.0. Commercial licences are available from the owner.
                </p>
                <a href={site.repository} className="closing-button">
                    <GitHubIcon />
                    Get Unyoke
                </a>
            </div>
            <svg viewBox="4 -6 60 66" className="closing-mark" aria-hidden="true" focusable="false" data-brand="mark">
                <path fill="currentColor" d={MARK_U} />
                <path fill="currentColor" d={MARK_BAR} className="closing-bar" />
            </svg>
            <div className="closing-small">
                <nav aria-label="Footer">
                    <ul className="flex flex-wrap gap-x-7">
                        {links.map(link => (
                            <li key={link.href}>
                                <a href={link.href} className="inline-block py-3 underline-offset-4 hover:underline">
                                    {link.label}
                                </a>
                            </li>
                        ))}
                    </ul>
                </nav>
                <p className="max-w-xl leading-relaxed text-pretty">
                    GitHub and GitHub Actions are trademarks of GitHub, Inc. Unyoke is not affiliated with or endorsed by GitHub.
                </p>
            </div>
        </div>
    </footer>
);

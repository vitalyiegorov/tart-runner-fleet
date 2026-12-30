import { GitHubIcon } from '@/components/icons';
import { PrintBox, YourLine } from '@/components/your-size';
import { repoFile, site } from '@/lib/site';
import { CLOSING_SCRIPT } from '@/lib/theme';

const links = [
    { label: 'AGPL-3.0 licence', href: repoFile('LICENSE') },
    { label: 'Commercial licences', href: site.owner },
    { label: 'Contributing', href: repoFile('CONTRIBUTING.md') },
    { label: 'CLA', href: repoFile('CLA.md') }
];

/** The machine from the first scene, empty again, and the reader's own line to take along. */
export const Closing = () => (
    <footer className="closing">
        <div className="closing-machine" aria-hidden="true">
            <span className="still-day" style={{ backgroundImage: 'url(/stills/closing-day.avif)' }} />
            <span className="still-night" style={{ backgroundImage: 'url(/stills/closing-night.avif)' }} />
        </div>
        <div className="sheet-wrap closing-grid">
            <h2 className="closing-title">Unyoke your builds.</h2>
            <div className="closing-take">
                <YourLine />
                <p className="mt-3 text-pretty">
                    Your line works once your machine offers all three labels. The{' '}
                    <a href={repoFile('config/fleet.example.json')} className="closing-link">
                        example configuration
                    </a>{' '}
                    ships the common sizes.
                </p>
                <div className="mt-7 flex flex-wrap items-center gap-x-7 gap-y-3">
                    <a href={site.repository} className="closing-button">
                        <GitHubIcon />
                        Get Unyoke
                    </a>
                    <PrintBox />
                </div>
            </div>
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
        <script dangerouslySetInnerHTML={{ __html: CLOSING_SCRIPT }} />
    </footer>
);

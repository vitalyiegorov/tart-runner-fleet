import { GitHubIcon } from '@/components/icons';
import { YourLine } from '@/components/your-size';
import { repoFile, site } from '@/lib/site';

const links = [
    { label: 'AGPL-3.0 licence', href: repoFile('LICENSE') },
    { label: 'Commercial licences', href: site.owner },
    { label: 'Contributing', href: repoFile('CONTRIBUTING.md') },
    { label: 'CLA', href: repoFile('CLA.md') }
];

/** The machine from the first scene, empty again, and the reader's own line to take along. */
export const Closing = () => (
    <footer className="closing">
        <div className="sheet-wrap closing-grid">
            <div>
                <h2 className="sheet-title max-w-[9ch]">Unyoke your builds.</h2>
                <p className="mt-6 max-w-md text-lg leading-relaxed text-pretty">
                    Open source under AGPL-3.0. Commercial licences are available from the owner.
                </p>
                <YourLine />
                <a href={site.repository} className="button-solid mt-6">
                    <GitHubIcon />
                    Get Unyoke
                </a>
            </div>
            <div className="closing-machine" aria-hidden="true">
                <span className="still-day" style={{ backgroundImage: 'url(/stills/closing-day.avif)' }} />
                <span className="still-night" style={{ backgroundImage: 'url(/stills/closing-night.avif)' }} />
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
    </footer>
);

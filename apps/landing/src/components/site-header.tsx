import { Lockup } from '@/components/brand';
import { GitHubIcon } from '@/components/icons';
import { LightsSwitch } from '@/components/lights-switch';
import { MotionSwitch } from '@/components/motion-switch';
import { site } from '@/lib/site';

const links = [
    { href: '#label', label: 'How it works' },
    { href: '#queue', label: 'Try it' },
    { href: '#promises', label: 'Promises' },
    { href: '#quick-start', label: 'Quick start' },
    { href: site.docs, label: 'Docs' }
];

export const SiteHeader = () => (
    <header className="site-header">
        <div className="sheet-wrap flex h-18 items-center justify-between gap-6">
            <a href="#top" className="rounded-md py-2" aria-label="Unyoke, back to top">
                <Lockup className="h-7 w-auto sm:h-8" />
            </a>
            <nav aria-label="Primary" className="hidden lg:block">
                <ul className="flex items-center gap-7 text-[0.9375rem] font-medium">
                    {links.map(link => (
                        <li key={link.href}>
                            <a href={link.href} className="py-3 hover:text-accent-text">
                                {link.label}
                            </a>
                        </li>
                    ))}
                </ul>
            </nav>
            <div className="flex items-center gap-1 sm:gap-3">
                <a href={site.docs} className="px-1 py-3 text-[0.9375rem] font-medium max-[359px]:hidden lg:hidden">
                    Docs
                </a>
                <MotionSwitch />
                <LightsSwitch />
                <a href={site.repository} aria-label="Unyoke on GitHub" className="grid size-11 place-items-center hover:text-accent-text">
                    <GitHubIcon className="size-6" />
                </a>
            </div>
        </div>
    </header>
);

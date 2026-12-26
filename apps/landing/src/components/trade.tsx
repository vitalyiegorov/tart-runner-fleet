import { OwnSize } from '@/components/your-size';

const rows = [
    { topic: 'Compute', rented: 'Metered runner minutes', owned: 'Macs and Linux machines you already have' },
    { topic: 'Sizes', rented: 'The provider’s list', owned: <OwnSize /> },
    { topic: 'Cache and artifacts', rented: 'Hosted quotas, over the internet', owned: 'Your own disks, on your own network' },
    { topic: 'Workflows', rented: 'GitHub Actions', owned: 'Still GitHub Actions. You change one label' },
    { topic: 'Upkeep', rented: 'Theirs', owned: 'Yours: power, disks and capacity' }
];

/** Rented against owned, including the part that gets harder. */
export const Trade = () => (
    <section aria-labelledby="trade" className="trade py-20 sm:py-28">
        <div className="sheet-wrap">
            <h2 id="trade" className="sheet-title">
                Your hardware. <span className="inline-block">The same GitHub Actions.</span>
            </h2>
            <div className="trade-sheet">
                <table className="trade-table">
                    <caption className="sr-only">Hosted runners compared with Unyoke on your own hardware</caption>
                    <thead>
                        <tr>
                            <th scope="col">
                                <span className="sr-only">Topic</span>
                            </th>
                            <th scope="col">Hosted runners</th>
                            <th scope="col">Unyoke</th>
                        </tr>
                    </thead>
                    <tbody>
                        {rows.map(row => (
                            <tr key={row.topic}>
                                <th scope="row">{row.topic}</th>
                                <td data-side="Hosted">{row.rented}</td>
                                <td data-side="Unyoke">{row.owned}</td>
                            </tr>
                        ))}
                    </tbody>
                </table>
            </div>
        </div>
    </section>
);

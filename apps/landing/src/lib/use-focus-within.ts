import { useState } from 'react';

import type { MouseEvent } from 'react';

/** Whether the reader is at work in this part of the page. Only then should it speak up. */
export const useFocusWithin = () => {
    const [isWithin, setIsWithin] = useState(false);
    const handlers = {
        /* Safari does not focus a button that is pressed with a pointer. */
        onClickCapture: ({ target }: MouseEvent) => {
            if (target instanceof Element) {
                target.closest('button')?.focus();
            }
        },
        onFocus: () => {
            setIsWithin(true);
        },
        onBlur: () => {
            setIsWithin(false);
        }
    };
    return { live: isWithin ? ('polite' as const) : ('off' as const), handlers };
};

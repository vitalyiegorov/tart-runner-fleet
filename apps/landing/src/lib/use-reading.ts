import { useSyncExternalStore } from 'react';

import type { Reading } from '@/stage/playground';

import { playground } from '@/lib/demo';
import { FIRST_READING } from '@/stage/playground';

/** What the page's one scheduler says now. */
export const useReading = (): Reading => useSyncExternalStore(playground.subscribe, playground.read, () => FIRST_READING);

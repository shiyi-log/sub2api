import { api } from './api';
import type { Bill } from './billing';
import type { PageLoader, SamplePage } from './requestSamples';

export const loadBills: PageLoader<Bill> = (query, signal) =>
  api<SamplePage<Bill>>(`/local/billing?${query}`, 'GET', undefined, signal);

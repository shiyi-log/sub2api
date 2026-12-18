import { api } from './api';
import type { Bill, Consumption } from './billing';
import type { PageLoader, SamplePage } from './requestSamples';

export const loadBills: PageLoader<Bill> = (query, signal) =>
  api<SamplePage<Bill>>(`/local/billing?${query}`, 'GET', undefined, signal);

export const loadSummary: PageLoader<Consumption> = (query, signal) =>
  api<SamplePage<Consumption>>(`/local/consumption-summary?${query}`, 'GET', undefined, signal);

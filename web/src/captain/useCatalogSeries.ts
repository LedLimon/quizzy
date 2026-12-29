import { useCallback, useEffect, useState } from 'react';
import type { Client, Schema } from '../api/client';
import type { SeriesInfo } from './options';

// Keep only the names from the team's listings, including those hidden by a narrower search.
export function useCatalogSeries(api: Client, teamId: string, editing: boolean, accessError: (error: unknown) => boolean) {
  const [rows, setRows] = useState<SeriesInfo[]>([]);
  const remember = useCallback((catalog: Schema['Catalog']) => {
    setRows(previous => {
      const byName = new Map(previous.map(row => [JSON.stringify(row), row]));
      for (const { conditions: { organizer, series, league } } of catalog.items) {
        const row = { organizer, series, league };
        byName.set(JSON.stringify(row), row);
      }
      return [...byName.values()];
    });
  }, []);

  // Opening the editor directly should not require visiting the catalog first.
  useEffect(() => {
    if (!editing || rows.length) return;
    const controller = new AbortController();
    const { signal } = controller;
    api.get('/teams/{teamId}/catalog', { path: { teamId } }, signal).then(result => {
      if (!signal.aborted) remember(result);
    }, error => {
      // Templates, history and manual entry still work if the listing is unavailable.
      if (!signal.aborted) accessError(error);
    });
    return () => controller.abort();
  }, [api, teamId, editing, rows.length, remember, accessError]);

  return { rows, remember };
}

import { useState } from 'react';
import type { Schema } from '../api/client';
import { ComboBox } from './ComboBox';
import { hasName, organizerKey, organizerOptions, relatedOptions } from './options';
import type { SeriesInfo } from './options';
import { starterSeries } from './series';

type Values = { organizer: string; series: string; league: string };
type Props = {
  rows: SeriesInfo[];
  settings?: Pick<Schema['Settings'], 'favoriteOrganizers' | 'favoriteLeagues'>;
  initial?: SeriesInfo;
  required?: boolean;
  value?: Values;
  onChange?: (values: Values) => void;
  issue?: (key: string) => string | undefined;
};

export function OrganizerFields({ rows, settings, initial, required, value, onChange, issue }: Props) {
  const [local, setLocal] = useState({
    organizer: initial?.organizer ?? '', series: initial?.series ?? '', league: initial?.league ?? '',
  });
  const current = value ?? local;
  const sources = [...rows, ...starterSeries];
  const options = {
    organizer: organizerOptions([...(settings?.favoriteOrganizers ?? []), ...rows.map(row => row.organizer)]),
    ...relatedOptions(current.organizer, sources, settings?.favoriteLeagues),
  };

  function change(key: keyof Values, text: string) {
    const next = { organizer: current.organizer, series: current.series, league: current.league, [key]: text };
    if (key === 'organizer' && organizerKey(text) !== organizerKey(current.organizer)) {
      const related = relatedOptions(text, sources);
      for (const field of ['series', 'league'] as const) {
        if (!text.trim() || !hasName(related[field], current[field])) next[field] = '';
      }
    }
    if (onChange) onChange(next);
    else setLocal(next);
  }

  function field(key: keyof Values, label: string, emptyLabel?: string) {
    const error = issue?.(key);
    return <div>
      <ComboBox name={key} label={label} options={options[key]} value={current[key]}
        required={required && key !== 'league'} emptyLabel={emptyLabel}
        aria-invalid={!!error} aria-describedby={error ? 'error-' + key : undefined}
        onChange={text => change(key, text)} />
      {error && <p className="cap-error" id={'error-' + key}>{error}</p>}
    </div>;
  }
  return <>
    {field('organizer', 'Организатор')}
    {field('series', 'Серия', required ? undefined : 'Без серии')}
    {field('league', 'Лига', 'Без лиги')}
  </>;
}

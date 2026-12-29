import { useState } from 'react';
import type { Schema } from '../api/client';
import { ComboBox } from './ComboBox';
import { DateTimeField } from './DateTimeField';
import { cityOptions, leagueOptions, organizerOptions, uniqueNames } from './options';
import { isTime } from './time';

type Defaults = Schema['Defaults'];

export function PublicationForm({ defaults, children, submit, label }: {
  defaults: Defaults;
  children: React.ReactNode;
  submit: (form: FormData, defaults: Defaults) => void;
  label: string;
}) {
  const [daily, setDaily] = useState(defaults.reminders.localTime !== null);
  const [error, setError] = useState('');
  function save(form: FormData) {
    const minToBook = Number(form.get('minToBook'));
    const capacity = Number(form.get('capacity'));
    const localTime = daily ? String(form.get('localTime')) : null;
    if (localTime !== null && !isTime(localTime)) return setError('Укажите время от 00:00 до 23:59.');
    if (capacity < minToBook) return setError('Лимит мест должен быть не меньше минимума для брони.');
    setError('');
    submit(form, {
      minToBook, capacity, waitlistEnabled: form.has('waitlistEnabled'),
      showPrice: form.has('showPrice'), showAddress: form.has('showAddress'),
      deadlineMinutesBeforeStart: Number(form.get('deadline')) || null,
      reminders: {
        localTime,
        dayBefore: form.has('dayBefore'), twoHoursBefore: form.has('twoHoursBefore'),
      },
    });
  }
  return <form className="cap-stack" onSubmit={e => { e.preventDefault(); save(new FormData(e.currentTarget)); }}>
    {children}
    <section className="cap-panel">
      <h2>Состав и бронь</h2>
      <div className="cap-pair">
        <label>Минимум для брони<input type="number" inputMode="numeric" name="minToBook"
          required min="1" max="2147483647" defaultValue={defaults.minToBook} /></label>
        <label>Лимит мест<input type="number" inputMode="numeric" name="capacity"
          required min="1" max="2147483647" defaultValue={defaults.capacity} /></label>
      </div>
      {error && <p role="alert" ref={el => { el?.scrollIntoView({ block: 'center' }); }}>{error}</p>}
      <label className="cap-check"><input name="waitlistEnabled" type="checkbox"
        defaultChecked={defaults.waitlistEnabled} />Включить резерв</label>
      <label>Срок заявки, минут до игры<input type="number" name="deadline" inputMode="numeric"
        min="1" max="153722867" placeholder="Без срока" defaultValue={defaults.deadlineMinutesBeforeStart ?? ''} /></label>
    </section>
    <section className="cap-panel settings-checks">
      <h2>Напоминания</h2>
      <label className="cap-check"><input type="checkbox" name="dayBefore"
        defaultChecked={defaults.reminders.dayBefore} />За день</label>
      <label className="cap-check"><input type="checkbox" checked={daily}
        onChange={e => setDaily(e.target.checked)} />В день игры</label>
      {daily && <DateTimeField label="Местное время" kind="time" required name="localTime"
        defaultValue={defaults.reminders.localTime ?? '12:00'} />}
      <label className="cap-check"><input type="checkbox" name="twoHoursBefore"
        defaultChecked={defaults.reminders.twoHoursBefore} />За два часа</label>
    </section>
    <section className="cap-panel settings-checks">
      <h2>В сообщении с играми</h2>
      <label className="cap-check"><input type="checkbox" name="showPrice"
        defaultChecked={defaults.showPrice} />Показывать цену</label>
      <label className="cap-check"><input type="checkbox" name="showAddress"
        defaultChecked={defaults.showAddress} />Показывать адрес</label>
    </section>
    <small>Только для новых игр. Для опубликованных выберите даты отдельно.</small>
    <button className="cap-primary">{label}</button>
  </form>;
}

function Favorites({ label, name, add, options, initial }: {
  label: string; name: string; add: string; options: string[]; initial: string[];
}) {
  const [text, setText] = useState(initial.join('\n'));
  const selected = uniqueNames(text.split('\n'));
  return <div className="cap-field">
    <label>{label}
      <textarea rows={2} name={name} value={text} onChange={event => setText(event.target.value)} />
    </label>
    <select aria-label={add} value="" onChange={event => setText([...selected, event.target.value].join('\n'))}>
      <option value="" disabled>{add}</option>
      {options.map(name => <option key={name}
        disabled={selected.some(item => item.toLocaleLowerCase('ru') === name.toLocaleLowerCase('ru'))}>{name}</option>)}
    </select>
  </div>;
}

export function Preferences({ settings, save }: {
  settings: Schema['Settings'];
  save: (body: Schema['EditSettings']) => void;
}) {
  const [error, setError] = useState('');
  function submit(form: FormData, defaults: Defaults) {
    const city = String(form.get('city')).trim();
    const timeZone = String(form.get('timeZone')).trim();
    if (!city) return setError('Введите город.');
    try {
      new Intl.DateTimeFormat('ru', { timeZone });
    } catch {
      return setError('Выберите часовой пояс из списка или введите его в формате Europe/Moscow.');
    }
    const list = (name: string) => [...new Set(String(form.get(name)).split('\n').map(s => s.trim()).filter(Boolean))];
    save({
      expectedVersion: settings.version, city, timeZone, defaults, providers: list('providers'),
      favoriteOrganizers: uniqueNames(list('favoriteOrganizers')), favoriteLeagues: uniqueNames(list('favoriteLeagues')),
    });
  }
  return <PublicationForm defaults={settings.defaults} submit={submit} label="Сохранить настройки">
    <section className="cap-panel">
      <ComboBox name="city" label="Город" required defaultValue={settings.city} options={cityOptions([settings.city])} />
      <label>Часовой пояс<input name="timeZone" required list="zones" autoCapitalize="none"
        defaultValue={settings.timeZone} /></label>
      <datalist id="zones">{['UTC', ...Intl.supportedValuesOf('timeZone')].map(zone =>
        <option key={zone} value={zone} />)}</datalist>
      {error && <p role="alert" ref={el => { el?.scrollIntoView({ block: 'center' }); }}>{error}</p>}
    </section>
    <section className="cap-panel">
      <h2>Афиша</h2>
      <small>По одному названию в строке</small>
      <label>Источники<textarea rows={2} name="providers" defaultValue={settings.providers.join('\n')} /></label>
      <Favorites label="Избранные организаторы" name="favoriteOrganizers" add="Добавить организатора"
        initial={settings.favoriteOrganizers} options={organizerOptions(settings.favoriteOrganizers)} />
      <Favorites label="Избранные лиги" name="favoriteLeagues" add="Добавить лигу"
        initial={settings.favoriteLeagues} options={leagueOptions(settings.favoriteLeagues)} />
    </section>
  </PublicationForm>;
}

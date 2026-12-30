import { useState } from 'react';
import type { Schema } from '../api/client';
import { GameArt, iconKeys, illustrations } from '../shared/GameArt';
import { organizerLogo } from '../shared/organizers/logo';
import { DateTimeField } from './DateTimeField';
import { OrganizerFields } from './OrganizerFields';
import { DraftBookingFields } from './DraftBookingFields';
import { changedFields, domain, initialForm, priceText, readDraftBooking, readForm } from './form';
import type { EditorData, Errors, Form } from './form';
import type { SeriesInfo } from './options';
import { isDay, isTime, localTime, toInstant, when } from './time';
import { editionTitle, quizPlease, seriesChoices, topLeague } from './series';

type Props = {
  data: EditorData;
  series: SeriesInfo[];
  settings?: Schema['Settings'];
  save: (fields: Schema['GameFields'], form: Form) => void;
  serverErrors: Errors;
  clearError: () => void;
};

export function GameEditor({ data, series, settings, save, serverErrors, clearError }: Props) {
  const { team, templates, members, detail } = data;
  const [initial] = useState(() => initialForm(data));
  const [form, setForm] = useState(initial);
  const [suggestion] = useState(() => detail ? 'bulb' as const : iconKeys[Math.floor(Math.random() * iconKeys.length)]);
  const city = detail ? detail.game.city : data.city;
  const logo = organizerLogo(form.organizer, city);
  const selectedIcon = form.icon ?? (logo ? null : suggestion);
  const [picked, setPicked] = useState('');
  const [{ choices, places }] = useState(() => seriesChoices(data.city ?? '', {
    showPrice: true, showAddress: true, ...data.defaults,
  }, data.history, data.venues));
  const choice = choices.find(c => c.key === picked);
  const prior = choice?.game;
  const [errors, setErrors] = useState<Errors>({});
  const [review, setReview] = useState<Schema['GameFields']>();
  const standard = initialForm({ ...data, detail: undefined });
  const published = detail?.game.status === 'PUBLISHED';
  const zone = team.timeZone;
  const template = templates.find(t => t.key === form.templateKey);
  const minimum = Number(form.minToBook);
  const booking = readDraftBooking(form, minimum, detail?.game);

  function offset(start: string, minutes?: number | null) {
    const time = toInstant(start, zone);
    return time && minutes ? localTime(Date.parse(time) + minutes * 60000, zone) : '';
  }

  function deadline(start: string, defaults: EditorData['defaults']) {
    return offset(start, -(defaults.deadlineMinutesBeforeStart ?? 0));
  }

  function choose(value: string) {
    const preset = choices.find(c => c.key === value);
    if (!preset && !choice) return change('templateKey', value);
    clearError();
    setErrors({});
    setPicked(preset?.key ?? '');
    const saved = preset ? undefined : templates.find(t => t.key === value);
    const next = initialForm(data, saved, preset?.game);
    if (isDay(form.startsAt.slice(0, 10))) {
      next.day = form.startsAt.slice(0, 10);
      next.startsAt = preset ? next.day + 'T' + next.clock : form.startsAt;
      next.endsAt = offset(next.startsAt, preset?.game.durationMinutes);
      next.bookingDeadlineAt = deadline(next.startsAt, preset?.game.defaults ?? saved?.defaults ?? data.defaults);
    }
    setForm(next);
  }

  function updateForm(next: Form) {
    clearError();
    setReview(undefined);
    setErrors({});
    setForm(next);
  }

  function initialDateTime(key: keyof Form) {
    const defaults = prior?.defaults ?? template?.defaults ?? data.defaults;
    const start = form.startsAt;
    const suggested = key === 'endsAt' ? offset(start, prior?.durationMinutes ?? 180)
      : key === 'bookingDeadlineAt' ? offset(start, -(defaults.deadlineMinutesBeforeStart ?? 60)) : '';
    return suggested || localTime(Date.now(), zone).slice(0, 10) + 'T19:30';
  }

  function change(key: keyof Form, value: string | boolean | null) {
    const next = { ...form, [key]: value };
    const defaults = prior?.defaults ?? template?.defaults ?? data.defaults;
    if (key === 'number' && prior && form.title === editionTitle(prior.title, form.number)) {
      next.title = editionTitle(prior.title, next.number);
    }
    if (key === 'templateKey') {
      const t = templates.find(t => t.key === value);
      const values = initialForm(data, t);
      const previous = initialForm(data, template);
      if (form.organizer === previous.organizer) next.organizer = values.organizer;
      if (next.organizer === values.organizer) {
        for (const k of ['series', 'league'] as const) {
          if (form.organizer !== next.organizer || form[k] === previous[k]) next[k] = values[k];
        }
      }
      for (const k of ['minToBook', 'capacity', 'waitlistEnabled',
        'captainId', 'localTime', 'dayBefore', 'twoHoursBefore'] as const) {
        if (form[k] === previous[k]) Object.assign(next, { [k]: values[k] });
      }
      if (form.bookingDeadlineAt === deadline(form.startsAt, defaults)) {
        next.bookingDeadlineAt = deadline(form.startsAt, t?.defaults ?? data.defaults);
      }
    }
    if (key === 'day' || key === 'clock') {
      next.startsAt = next.day && next.clock ? next.day + 'T' + next.clock : '';
      if (form.endsAt === offset(form.startsAt, prior?.durationMinutes)) {
        next.endsAt = offset(next.startsAt, prior?.durationMinutes);
      }
    }
    if (next.startsAt !== form.startsAt && !detail && form.bookingDeadlineAt === deadline(form.startsAt, defaults)) {
      next.bookingDeadlineAt = deadline(next.startsAt, defaults);
    }
    if (form.minToBook !== next.minToBook) next.acceptBelowMinimum = false;
    updateForm(next);
  }

  const issue = (name: string) => errors[name] ?? serverErrors[name];
  function field(key: keyof Form, label: string, type = 'text', options?: Record<string, string>) {
    const error = (key === 'day' && (!isDay(form.day) || isTime(form.clock))) ||
      (key === 'clock' && isDay(form.day) && !isTime(form.clock))
      ? issue('startsAt') : issue(key);
    const props = {
      name: key, 'aria-label': label, 'aria-invalid': !!error,
      'aria-describedby': error ? 'error-' + key : undefined,
    };
    const value = String(form[key]);
    const checkbox = type === 'checkbox';
    const modified = ['minToBook', 'capacity', 'localTime', 'dayBefore', 'twoHoursBefore', 'waitlistEnabled']
      .includes(key) && form[key] !== standard[key];
    const message = error && <p className="cap-error" id={'error-' + key}>{error}</p>;
    if (type === 'date' || type === 'time' || type === 'datetime') {
      return <div>
        <DateTimeField {...props} label={label} kind={type} value={value} modified={modified}
          initial={type === 'time' ? undefined : () => initialDateTime(key)}
          required={key === 'day' || key === 'clock' || key === 'startsAt'} onChange={next => change(key, next)} />
        {message}
      </div>;
    }
    return <div>
      <label className={checkbox ? 'cap-check' : undefined}>
        {checkbox && <input {...props} type="checkbox" checked={!!form[key]} onChange={e => change(key, e.target.checked)} />}
        <span>{label}{modified && <small> · изменено</small>}</span>
        {options ? <select {...props} value={value} onChange={e => change(key, e.target.value)}>
          {Object.entries(options).map(([v, title]) => <option key={v} value={v}>{title}</option>)}
        </select> : !checkbox && <input {...props}
          type={type === 'decimal' ? 'text' : type} inputMode={type === 'decimal' ? 'decimal' : type === 'number' ? 'numeric' : undefined}
          value={value} onChange={e => change(key, e.target.value)} />}
      </label>
      {message}
    </div>;
  }
  const select = (key: keyof Form, label: string, options: Record<string, string>) => field(key, label, 'select', options);
  const check = (key: keyof Form, label: string) => field(key, label, 'checkbox');

  function submit() {
    const result = readForm(form, data);
    setErrors(result.errors);
    if (Object.keys(result.errors).length) {
      requestAnimationFrame(() => document.querySelector<HTMLElement>('.captain [aria-invalid="true"]')?.focus());
      return;
    }
    const fields = detail ? changedFields(result.fields, readForm(initial, data).fields) : result.fields;
    if (!detail) fields.icon = selectedIcon;
    if (!Object.keys(fields).length && !form.clearInactiveCreator) return setErrors({ form: 'Измените хотя бы одно поле' });
    if (published) {
      setReview(fields);
      return;
    }
    save(fields, form);
  }

  if (review && !Object.keys(serverErrors).length) {
    const previous = readForm(initial, data).fields;
    const current = readForm(form, data).fields;
    const notify = ['startsAt', 'endsAt', 'venue', 'address', 'format', 'instructions', 'price'].some(k => k in review);
    return <section className="cap-panel" ref={el => { el?.scrollIntoView(); }}>
      <h2>{notify ? 'Предпросмотр уведомления' : 'Подтверждение изменений'}</h2>
      <p>Только для игры «{previous.title}» команды «{team.teamName}»</p>
      {'captainId' in review && <p>Открытые задачи перейдут новому капитану.
        {!team.canManageTeam && ' Вы потеряете доступ к управлению этой игрой.'}</p>}
      <strong>{when(previous.startsAt!, zone)} · {zone}</strong>
      {notify && <p>Для состава и резерва команды «{team.teamName}»</p>}
      {[previous, current].map((item, i) => <div key={i}>
        <b>{i ? 'Теперь' : 'Было'}</b>
        {'title' in review && <p>{item.title}</p>}
        {'icon' in review && <div className="game-heading">
          <GameArt conditions={{ organizer: item.organizer ?? null, icon: item.icon }} city={city} />
          <span>Иконка · {item.icon ? illustrations[item.icon].label : 'По умолчанию'}</span>
        </div>}
        {notify && <>
          <p>{when(item.startsAt!, zone)}{item.endsAt && ' — ' + when(item.endsAt, zone)}</p>
          <p>{item.format === 'ONLINE' ? 'Онлайн · ' + item.instructions : [item.venue, item.address].join(' · ')}</p>
          <p>{priceText(item.price!)}</p>
        </>}
        {'captainId' in review && <p>Капитан · {members.find(m => m.memberId === item.captainId)?.displayName}</p>}
        {'minToBook' in review && <p>Минимум · {item.minToBook}</p>}
        {'capacity' in review && <p>Лимит · {item.capacity}</p>}
        {'waitlistEnabled' in review && <p>Резерв · {item.waitlistEnabled ? 'включён' : 'выключен'}</p>}
        {'bookingDeadlineAt' in review && <p>Срок заявки · {item.bookingDeadlineAt ? when(item.bookingDeadlineAt, zone) : 'нет'}</p>}
        {'reminders' in review && <p>Напоминания · {[
          item.reminders?.localTime, item.reminders?.dayBefore && 'за сутки', item.reminders?.twoHoursBefore && 'за два часа',
        ].filter(Boolean).join(', ') || 'выключены'}</p>}
        {([
          ['organizer', 'Организатор'], ['series', 'Серия'], ['league', 'Лига'], ['number', 'Номер'],
          ['season', 'Сезон'], ['organizerLimit', 'Лимит организатора'], ['limitCorrectionReason', 'Причина исправления'],
          ['organizerUrl', 'Ссылка'], ['note', 'Заметка'],
        ] as const).map(([key, title]) => key in review && <p key={key}>{title} · {item[key] ?? 'нет'}</p>)}
      </div>)}
      <button className="cap-primary" onClick={() => save(review, form)}>Подтвердить изменения</button>
      <button onClick={() => setReview(undefined)}>Вернуться к правке</button>
    </section>;
  }

  const units = { PER_PERSON: 'С человека', PER_TEAM: 'За команду', UNKNOWN: 'Уточняется' };
  const host = domain(form.organizerUrl.trim());
  return <form className="cap-stack" noValidate onChange={() => setReview(undefined)}
    onSubmit={event => { event.preventDefault(); submit(); }}>
    <section className="cap-panel">
      <h2>{detail ? 'Изменить игру' : 'Новая игра'}</h2>
      {detail?.game.status === 'DRAFT' && detail.management?.inactiveCreator && <fieldset className="cap-stack">
        <legend>«{detail.game.conditions.title}» · {when(detail.game.conditions.startsAt, zone)}</legend>
        <p>Автор вышел из команды. Его отметка «Я тоже играю» мешает публикации.</p>
        {check('clearInactiveCreator', 'Снять автозапись автора')}
        <small>При публикации никто не займёт место автора автоматически. После сохранения откройте предпросмотр заново.</small>
      </fieldset>}
      {!detail && (choices.length > 0 || templates.length > 0) && <label>Шаблон
        <select aria-label="Шаблон" value={picked || form.templateKey} onChange={event => choose(event.target.value)}>
          <option value="">{choices.length ? 'Избранное и готовые шаблоны' : 'Настройки команды'}</option>
          {[...new Set(choices.map(c => c.group))].map(group => <optgroup key={group} label={group}>
            {choices.filter(c => c.group === group).map(c => <option key={c.key} value={c.key}>{c.label}</option>)}
          </optgroup>)}
          {templates.length > 0 && <optgroup label="Шаблоны команды">
            {templates.map(t => <option key={t.key} value={t.key}>{t.organizer} · {t.series}</option>)}
          </optgroup>}
        </select>
      </label>}
      {choice && <small>{choice.fromHistory ? 'Условия последней публикации команды.' : 'Пример для первой игры в Петербурге.'}
        {' '}Проверьте время, площадку, цену и состав. Все поля можно изменить.</small>}
      {form.organizer === quizPlease && form.league.trim().toUpperCase() === topLeague &&
        <small>ТОП-ЛИГА проводит закрытые игры. Проверьте допуск команды у организатора.</small>}
      {field('title', 'Название')}
      {choice && form.organizer === quizPlease && <small>Тему выпуска можно дописать в названии, сохранив серию для избранного.</small>}
      {!detail?.management?.catalogEventId && <fieldset className="cap-icons">
        <legend>Иконка игры</legend>
        {logo && <button type="button" className="cap-logo" aria-pressed={!form.icon}
          onClick={() => change('icon', null)}>
          <img src={logo} alt="" /> Логотип {form.organizer.trim()}
        </button>}
        <div className="cap-illustrations">
          {iconKeys.map(key => <button key={key} type="button" aria-pressed={selectedIcon === key}
            onClick={() => change('icon', key)}>
            <img src={illustrations[key].src} alt="" />
            {illustrations[key].label}
          </button>)}
        </div>
        {issue('icon') && <p className="cap-error">{issue('icon')}</p>}
      </fieldset>}
      {choice ? <>
        {field('number', 'Номер')}
        <div className="cap-pair">{field('day', 'Дата игры', 'date')}{field('clock', 'Время начала', 'time')}</div>
      </> : field('startsAt', 'Начало', 'datetime')}
      {field('endsAt', 'Окончание', 'datetime')}
      <small>Время команды · {zone}. Без окончания игра длится 3 часа.</small>
      {select('format', 'Формат', { ...(form.format === 'UNKNOWN' ? { UNKNOWN: 'Выберите формат' } : {}), OFFLINE: 'Очно', ONLINE: 'Онлайн' })}
      {form.format === 'ONLINE' ? <>
        {field('instructions', 'Как подключиться')}
        <small>Инструкции видны участникам. Не указывайте секретные коды.</small>
      </> : <>
        {!detail && places.length > 0 && <label>Выбрать площадку
          <select aria-label="Выбрать площадку" value="" onChange={event => {
            const place = places[Number(event.target.value)];
            if (!place) return;
            clearError();
            setErrors({});
            setForm({ ...form, venue: place.name, address: place.address });
          }}>
            <option value="" disabled>Площадки и адреса</option>
            {places.map((place, i) => <option key={i} value={i}>{place.name} · {place.address}</option>)}
          </select>
        </label>}
        {field('venue', 'Площадка')}{field('address', 'Адрес')}
      </>}
    </section>
    <section className="cap-panel">
      <h2>Команда</h2>
      {select('captainId', 'Капитан', { '': 'Выберите участника', ...Object.fromEntries(members.map(m => [m.memberId, m.displayName])) })}
      {!detail && <>{check('joinCreator', 'Я тоже играю')}<small>Назначение капитана само по себе не занимает место.</small></>}
      <div className="cap-pair">
        {field('minToBook', published ? 'Минимум' : 'Минимум для брони', 'number')}
        {field('capacity', published ? 'Лимит' : 'Лимит мест', 'number')}
      </div>
      {field('organizerLimit', 'Лимит организатора', 'number')}
      {initial.organizerLimit && initial.organizerLimit !== form.organizerLimit && field('limitCorrectionReason', 'Причина исправления лимита')}
      {check('waitlistEnabled', 'Вести резерв')}
    </section>
    <section className="cap-panel">
      <h2>Стоимость</h2>
      {select('unit', 'Цена', { ...units, FREE: 'Бесплатно' })}
      {form.unit.startsWith('PER_') && field('amount', 'Стоимость, ₽', 'decimal')}
      {select('kind', 'Доплата', { '': 'Нет', DEPOSIT: 'Депозит', MIN_ORDER: 'Минимальный заказ', OTHER: 'Другое' })}
      {form.kind && <>
        {select('extraUnit', 'Расчёт доплаты', units)}
        {field('extraAmount', 'Доплата, ₽', 'decimal')}
        {field('description', 'Пояснение к доплате')}
      </>}
      {field('sourceText', 'Исходный текст о цене')}
    </section>
    <section className="cap-panel">
      <h2>Организатор и бронь</h2>
      <OrganizerFields value={form} onChange={values => updateForm({ ...form, ...values })} issue={issue}
        settings={settings} rows={[initial, ...templates, ...(data.history ?? []), ...series]} />
      <div className="cap-pair">{!choice && field('number', 'Номер')}{field('season', 'Сезон')}</div>
      {field('organizerUrl', 'Ссылка на игру или бронь', 'url')}
      {host && <small><a target="_blank" rel="noreferrer" href={form.organizerUrl.trim()}>{host}</a> · Ссылка не подтверждает бронь</small>}
      {!published && <DraftBookingFields value={form} change={value => updateForm({ ...form, ...value })}
        minToBook={minimum} showAcceptance={booking.showAcceptance} errors={{ ...serverErrors, ...errors }} />}
      {field('bookingDeadlineAt', 'Срок подачи заявки', 'datetime')}
    </section>
    <section className="cap-panel">
      <h2>Напоминания</h2>
      {field('localTime', 'В день игры', 'time')}
      <small>Оставьте время пустым, чтобы отключить.</small>
      {check('dayBefore', 'За сутки')}{check('twoHoursBefore', 'За два часа')}
      {choice && <>{check('showPrice', 'Показывать цену')}{check('showAddress', 'Показывать адрес')}</>}
      {field('note', 'Заметка')}
    </section>
    {Object.keys(errors).length > 0 && <p role="alert">{errors.form ?? 'Исправьте отмеченные поля'}</p>}
    <button className="cap-primary" type="submit">{published ? 'Проверить изменения' : 'Сохранить черновик'}</button>
  </form>;
}

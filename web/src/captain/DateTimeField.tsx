import { useId, useLayoutEffect, useRef, useState } from 'react';
import { Icon } from '../shared/Icon';
import { calendarMonth, displayValue, inputValue, isDay, isTime } from './time';

const formats = { date: 'ДД.ММ.ГГГГ', time: 'ЧЧ:ММ', datetime: 'ДД.ММ.ГГГГ ЧЧ:ММ' };
type Kind = keyof typeof formats;
type Props = {
  kind: Kind;
  name: string;
  label: string;
  required?: boolean;
  min?: string;
  max?: string;
  initial?: () => string;
  defaultValue?: string;
  value?: string;
  onChange?: (value: string) => void;
  modified?: boolean;
  'aria-invalid'?: boolean;
  'aria-describedby'?: string;
};

// Insert separators when typing on a phone's number pad, without interfering with deletion.
function typedValue(text: string, kind: Kind) {
  const mask = formats[kind];
  if (text.length > mask.length || !/\d$/.test(text)) return text;
  const digits = text.replace(/[. :]/g, '');
  if (!/^\d+$/.test(digits)) return text;
  let result = '';
  for (const digit of digits) {
    if (/[. :]/.test(mask[result.length])) result += mask[result.length];
    result += digit;
  }
  return result;
}

export function DateTimeField({ kind, label, value, defaultValue = '', onChange, min, max, initial,
  modified, ...props }: Props) {
  const id = useId();
  const [local, setLocal] = useState(defaultValue);
  const [open, setOpen] = useState(false);
  const current = value ?? local;
  const text = displayValue(current);
  function change(next: string) {
    if (value === undefined) setLocal(next);
    onChange?.(next);
  }
  return <div className="cap-field">
    <label htmlFor={id}>{label}{modified && <small> · изменено</small>}</label>
    <div className="cap-control cap-temporal">
      <input {...props} id={id} aria-label={label} autoComplete="off" inputMode="numeric"
        placeholder={formats[kind]} value={text} maxLength={formats[kind].length}
        onChange={event => {
          const input = event.target;
          const append = input.selectionStart === input.value.length && input.value.length > text.length;
          change(inputValue(append ? typedValue(input.value, kind) : input.value));
        }} onKeyDown={event => {
          if (event.altKey && event.key === 'ArrowDown') {
            event.preventDefault();
            setOpen(true);
          }
        }} />
      <button className="cap-trigger" type="button" aria-haspopup="dialog" title={'Выбрать · ' + label}
        onClick={() => setOpen(true)}>
        <Icon name={kind === 'time' ? 'clock' : 'calendar'} size={19} />
      </button>
    </div>
    {open && <Picker kind={kind} label={label} min={min} max={max} required={props.required}
      initial={initial} value={current} close={() => setOpen(false)} onChange={change} />}
  </div>;
}

const monthFormat = new Intl.DateTimeFormat('ru-RU', { month: 'long', year: 'numeric', timeZone: 'UTC' });
const two = (n: number) => String(n).padStart(2, '0');
const minutes = Array.from({ length: 60 }, (_, i) => two(i));

function Picker({ kind, label, min, max, initial, required, value, onChange, close }:
  Pick<Props, 'kind' | 'label' | 'min' | 'max' | 'initial' | 'required'> & {
    value: string; onChange: (value: string) => void; close: () => void;
  }) {
  const ref = useRef<HTMLDialogElement>(null);
  useLayoutEffect(() => {
    const dialog = ref.current!;
    dialog.showModal();
    return () => dialog.close();
  }, []);

  const [fallback] = useState(initial ?? (() => ''));
  const [date, time] = kind === 'time' ? ['', value] : value.split('T');
  const inRange = (day: string) => (!min || day >= min) && (!max || day <= max);
  const [day, setDay] = useState(isDay(date) && inRange(date) ? date : min ?? fallback.slice(0, 10));
  const [month, setMonth] = useState(day.slice(0, 7));
  const [hour, setHour] = useState(isTime(time) ? time.slice(0, 2) : fallback.slice(11, 13) || '12');
  const [minute, setMinute] = useState(isTime(time) ? time.slice(3) : fallback.slice(14, 16) || '00');
  const clock = hour + ':' + minute;
  function finish(next?: string) {
    if (next !== undefined) onChange(next);
    close();
  }

  return <dialog ref={ref} className="cap-picker" aria-label={label}
    onCancel={event => { event.stopPropagation(); event.preventDefault(); close(); }}>
    <div className="cap-picker-head">
      <strong>{label}</strong>
      <button type="button" aria-label="Отмена" onClick={() => close()}>×</button>
    </div>
    {kind !== 'time' && <Calendar month={month} day={day} min={min} max={max} move={setMonth}
      select={kind === 'date' ? finish : setDay} />}
    {kind !== 'date' && <>
      <div className="cap-clock">
        <select aria-label="Часы" value={hour} onChange={event => setHour(event.target.value)}>
          {minutes.slice(0, 24).map(h => <option key={h}>{h}</option>)}
        </select>
        <strong>:</strong>
        <select aria-label="Минуты" value={minute} onChange={event => setMinute(event.target.value)}>
          {minutes.map(m => <option key={m}>{m}</option>)}
        </select>
      </div>
      <button type="button" className="cap-primary" onClick={() => finish(kind === 'time' ? clock : day + 'T' + clock)}>
        Готово · {kind === 'time' ? clock : displayValue(day) + ' ' + clock}
      </button>
    </>}
    {!required && value && <button type="button" onClick={() => finish('')}>Очистить</button>}
  </dialog>;
}

function Calendar({ month, day, min, max, move, select }: {
  month: string; day: string; min?: string; max?: string;
  move: (month: string) => void; select: (day: string) => void;
}) {
  const { column, count, previous, next } = calendarMonth(month);
  return <>
    <div className="cap-picker-head">
      <button type="button" aria-label="Предыдущий месяц" disabled={!!min && previous < min.slice(0, 7)}
        onClick={() => move(previous)}>‹</button>
      <strong aria-live="polite">{monthFormat.format(new Date(month + '-01'))}</strong>
      <button type="button" aria-label="Следующий месяц" disabled={!!max && next > max.slice(0, 7)}
        onClick={() => move(next)}>›</button>
    </div>
    <div className="cap-calendar">
      {['Пн', 'Вт', 'Ср', 'Чт', 'Пт', 'Сб', 'Вс'].map(label => <small key={label}>{label}</small>)}
      {Array.from({ length: count }, (_, i) => {
        const date = month + '-' + two(i + 1);
        return <button key={date} type="button" style={i === 0 ? { gridColumn: column } : undefined}
          aria-label={displayValue(date)} aria-pressed={day === date}
          disabled={!!min && date < min || !!max && date > max}
          onClick={() => select(date)}>{i + 1}</button>;
      })}
    </div>
  </>;
}

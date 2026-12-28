import { useEffect, useEffectEvent, useLayoutEffect, useRef, useState } from 'react';
import type { FormEvent } from 'react';
import { canEditGameResult, loadArchivedGame } from '../api/archive';
import { ApiError } from '../api/client';
import type { Client, Schema } from '../api/client';
import type { GameTarget } from '../api/games';
import { StateMessage } from '../shared/StateMessage';
import './results.css';

type Detail = Awaited<ReturnType<typeof loadArchivedGame>>;
type SaveResult = Schema['SaveResult'];
type AccessError = (error: unknown) => boolean;

const fields = [
  { name: 'score', label: 'Баллы', inputMode: 'decimal', message: 'Укажите баллы числом от нуля' },
  { name: 'place', label: 'Место', inputMode: 'numeric', message: 'Укажите место целым числом от 1' },
  { name: 'totalTeams', label: 'Всего команд', inputMode: 'numeric', message: 'Укажите число команд целым числом от 1' },
] as const;
type Field = typeof fields[number]['name'];
type Errors = Partial<Record<Field, string>>;
const formatScore = new Intl.NumberFormat('ru-RU', { useGrouping: false, maximumSignificantDigits: 21 });

export function GameResults({ api, game, profileSignal, accessError, onLoad, onSaved, backLabel, onBack }: {
  api: Client;
  game: GameTarget;
  profileSignal: AbortSignal;
  accessError: AccessError;
  onLoad: (detail: Detail) => void;
  onSaved: (detail: Detail) => void;
  backLabel: string;
  onBack: () => void;
}) {
  const [detail, setDetail] = useState<Detail>();
  const [verified, setVerified] = useState<AbortSignal>();
  const [attempt, setAttempt] = useState(0);
  const [failed, setFailed] = useState(false);
  const [conflict, setConflict] = useState(false);
  const back = useRef<HTMLButtonElement>(null);
  const loaded = useEffectEvent(onLoad);
  const loading = detail === undefined;

  useLayoutEffect(() => { if (loading) back.current?.focus(); }, [loading]);

  useEffect(() => {
    const controller = new AbortController();
    const signal = AbortSignal.any([profileSignal, controller.signal]);
    if (signal.aborted) return;
    profileSignal.addEventListener('abort', () => setVerified(undefined), { signal: controller.signal });
    loadArchivedGame(api, game, signal).then(value => {
      if (signal.aborted) return;
      loaded(value);
      setFailed(false);
      setVerified(profileSignal);
      // Refresh permissions and the underlying card, but keep the version
      // the draft started from until a save conflict forces a reload.
      setDetail(current => current ?? value);
    }).catch(error => {
      if (!signal.aborted && !accessError(error)) setFailed(true);
    });
    return () => controller.abort();
  }, [api, game, profileSignal, attempt, accessError]);

  function reload() {
    setFailed(false);
    setAttempt(value => value + 1);
  }

  if (detail && canEditGameResult(detail.game)) return <>
    {failed && <StateMessage kind="error" title="Не удалось проверить право на изменение итогов"
      action={{ label: 'Повторить', onClick: reload }} />}
    <ResultsForm api={api} detail={detail} accessError={accessError} onSaved={onSaved} conflict={conflict}
      canSave={verified === profileSignal && !profileSignal.aborted}
      onConflict={() => { setDetail(undefined); setConflict(true); reload(); }}
      backLabel={backLabel} onBack={onBack} />
  </>;

  return <>
    <button ref={back} className="game-text-action" type="button" onClick={onBack}>{backLabel}</button>
    {failed ? <StateMessage kind="error" title={conflict ? 'Не удалось загрузить актуальные итоги' : 'Не удалось загрузить итоги'}
      action={{ label: 'Повторить', onClick: reload }} />
      : <StateMessage kind="loading" title="Загружаем итоги…" />}
  </>;
}

function ResultsForm({ api, detail, accessError, onSaved, canSave, conflict, onConflict, backLabel, onBack }: {
  api: Client;
  detail: Detail;
  accessError: AccessError;
  onSaved: (detail: Detail) => void;
  canSave: boolean;
  conflict: boolean;
  onConflict: () => void;
  backLabel: string;
  onBack: () => void;
}) {
  const { game, snapshot: { lineup } } = detail;
  const { result, conditions } = game;
  const [values, setValues] = useState({
    score: result?.score != null ? formatScore.format(result.score) : '',
    place: String(result?.place ?? ''),
    totalTeams: String(result?.totalTeams ?? ''),
  });
  const [attended, setAttended] = useState(() => new Set(
    result?.attendedRegistrationIds ?? lineup.main.map(person => person.registrationId),
  ));
  const [errors, setErrors] = useState<Errors>({});
  const [problem, setProblem] = useState('');
  const [saving, setSaving] = useState(false);
  const heading = useRef<HTMLHeadingElement>(null);
  const form = useRef<HTMLFormElement>(null);
  const lifetime = useRef<AbortController>(null);
  const inFlight = useRef(false);
  const retry = useRef<{ key: string; send: (signal: AbortSignal) => Promise<Schema['Result']> }>(null);

  useLayoutEffect(() => { heading.current?.focus(); }, []);
  useEffect(() => {
    const controller = new AbortController();
    lifetime.current = controller;
    return () => controller.abort();
  }, []);

  function markErrors(next: Errors) {
    setErrors(next);
    const field = fields.find(({ name }) => next[name]);
    if (field) {
      const input = form.current?.elements.namedItem(field.name);
      if (input instanceof HTMLInputElement) input.focus();
    }
  }

  async function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const signal = lifetime.current?.signal;
    if (!canSave || !signal || signal.aborted || inFlight.current) return;

    const next: Errors = {};
    const body: SaveResult = {
      score: null, place: null, totalTeams: null,
      expectedVersion: result?.version ?? 0,
      attendedRegistrationIds: [...attended],
    };
    for (const { name, message } of fields) {
      const text = values[name].trim();
      if (text === '') continue;
      const number = Number(text.replace(',', '.'));
      const valid = name === 'score'
        ? /^\d+(?:[.,]\d+)?$/.test(text) && Number.isFinite(number)
        : /^\d+$/.test(text) && Number.isSafeInteger(number) && number >= 1;
      if (valid) body[name] = number;
      else next[name] = message;
    }
    if (body.place !== null && body.totalTeams !== null && body.place > body.totalTeams) {
      next.place = 'Место не может быть больше числа команд';
    }

    setProblem('');
    markErrors(next);
    if (Object.keys(next).length > 0) return;

    const key = JSON.stringify(body);
    inFlight.current = true;
    setSaving(true);
    let fieldErrors: Errors | undefined;
    try {
      if (retry.current?.key !== key) {
        const { teamId, gameId } = game;
        const send = api.command('put', '/teams/{teamId}/games/{gameId}/result', { path: { teamId, gameId }, body });
        retry.current = { key, send };
      }
      const saved = await retry.current.send(signal);
      if (!signal.aborted) onSaved({ ...detail, game: { ...game, result: saved } });
    } catch (error) {
      if (signal.aborted || accessError(error)) return;
      if (error instanceof ApiError && error.status < 500) retry.current = null;
      if (error instanceof ApiError && error.status === 409) {
        onConflict();
      } else if (error instanceof ApiError && error.status === 422) {
        fieldErrors = {};
        for (const { field, message } of error.detail?.fieldErrors ?? []) {
          const known = fields.find(({ name }) => name === field);
          if (known) fieldErrors[known.name] = message;
        }
        if (Object.keys(fieldErrors).length === 0) setProblem('Проверьте данные и повторите сохранение');
      } else {
        setProblem('Не удалось подтвердить сохранение итогов. Попробуйте ещё раз.');
      }
    } finally {
      inFlight.current = false;
      if (!signal.aborted) setSaving(false);
    }
    if (!signal.aborted && fieldErrors) setErrors(fieldErrors);
  }

  // Focus the first server-rejected input after the disabled fieldset is enabled.
  useLayoutEffect(() => {
    if (saving) return;
    const invalid = form.current?.querySelector<HTMLInputElement>('input[aria-invalid="true"]');
    invalid?.focus();
  }, [saving]);

  const date = new Intl.DateTimeFormat('ru-RU', {
    day: 'numeric', month: 'long', year: 'numeric', timeZone: game.timeZone,
  });

  return <>
    <button className="game-text-action" type="button" onClick={onBack} disabled={saving}>{backLabel}</button>
    <form className="game-results" ref={form} onSubmit={submit} aria-labelledby="game-results-title" autoComplete="off">
      <header className="results-heading">
        <h2 id="game-results-title" ref={heading} tabIndex={-1}>Итоги игры</h2>
        <h3>{conditions.title}</h3>
        <p><span>{game.teamName}</span> · <time dateTime={conditions.startsAt}>{date.format(new Date(conditions.startsAt))}</time></p>
      </header>
      {conflict && <p className="results-notice" role="status">Итоги изменились. Проверьте актуальные данные перед сохранением.</p>}
      <fieldset className="results-editable" disabled={saving}>
        <div className="results-numbers">
          {fields.map(({ name, label, inputMode }) => (
            <div className="results-number" key={name}>
              <label htmlFor={`results-${name}`}>{label}</label>
              <input id={`results-${name}`} name={name} inputMode={inputMode} value={values[name]}
                aria-invalid={errors[name] ? true : undefined}
                aria-describedby={errors[name] ? `results-${name}-error` : undefined}
                onChange={event => {
                  setValues({ ...values, [name]: event.target.value });
                  setErrors({ ...errors, [name]: undefined });
                }} />
              {errors[name] && <p className="results-error" id={`results-${name}-error`}>{errors[name]}</p>}
            </div>
          ))}
        </div>
        <section className="results-attendance" aria-labelledby="results-attendance-title">
          <div className="results-count">
            <h3 id="results-attendance-title">Кто пришёл</h3>
            <p role="status">Пришли: {attended.size}</p>
          </div>
          {([
            { label: 'Основной состав', people: lineup.main },
            { label: 'Резерв', people: lineup.waitlist },
          ]).filter(group => group.people.length > 0).map(({ label, people }) => (
            <fieldset key={label} className="results-people">
              <legend>{label}</legend>
              {people.map(person => (
                <label key={person.registrationId}>
                  <input type="checkbox" checked={attended.has(person.registrationId)} onChange={event => {
                    const checked = event.target.checked;
                    setAttended(current => {
                      const next = new Set(current);
                      if (checked) next.add(person.registrationId);
                      else next.delete(person.registrationId);
                      return next;
                    });
                  }} />
                  <span>{person.displayName}{person.memberId === null && person.displayName !== 'Гость' && <small> · гость</small>}</span>
                </label>
              ))}
            </fieldset>
          ))}
        </section>
      </fieldset>
      <div className="results-submit">
        {problem && <p className="results-error" role="alert">{problem}</p>}
        <button className="action" disabled={saving || !canSave} type="submit">{saving ? 'Сохраняем…' : 'Сохранить итоги'}</button>
      </div>
    </form>
  </>;
}

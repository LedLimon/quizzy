import { useEffect, useState } from 'react';
import type { Client, Schema } from '../api/client';
import { settingsApi } from '../api/settings';
import { Icon } from '../shared/Icon';
import { messageLabel } from './Publications';

type Props = {
  api: Client;
  teamId: string;
  games: Schema['Game'][];
  permissionsTask: boolean;
  open: (id?: string) => void;
  accessError: (error: unknown) => boolean;
};

export function DeliveryTasks({ api, teamId, games, permissionsTask, open, accessError }: Props) {
  const [items, setItems] = useState<Schema['PublicationRecord'][]>();
  const [failed, setFailed] = useState(false);
  const [all, setAll] = useState(false);

  useEffect(() => {
    const service = settingsApi(api, teamId);
    let timer: number | undefined;
    let request: AbortController | undefined;
    async function check() {
      if (document.hidden || request) return;
      const controller = new AbortController();
      request = controller;
      const { signal } = controller;
      let delay = 30000;
      try {
        const records = await service.publications(signal);
        if (signal.aborted) return;
        setItems(records);
        setFailed(false);
        if (records.some(p => p.delivery.status === 'PENDING')) delay = 5000;
      } catch (error) {
        if (signal.aborted || accessError(error)) return;
        setFailed(true);
      } finally {
        if (request === controller) request = undefined;
      }
      timer = window.setTimeout(check, delay);
    }
    function stop() {
      window.clearTimeout(timer);
      request?.abort();
      request = undefined;
    }
    function resume() {
      stop();
      void check();
    }
    void check();
    document.addEventListener('visibilitychange', resume);
    return () => {
      stop();
      document.removeEventListener('visibilitychange', resume);
    };
  }, [api, teamId, games, accessError]);

  const blocked = items?.find(p => !p.delivery.canSend);
  const issues = items?.filter(p => p.delivery.status === 'FAILED' || p.delivery.status === 'UNKNOWN') ?? [];
  function task(title: string, hint: string, id?: string) {
    return <button key={id} className="cap-task" onClick={() => open(id)}>
      <Icon name="alert" />
      <strong>{title}</strong>
      <small className="cap-urgent">{hint}</small>
    </button>;
  }

  // A single loss of chat permissions can affect every message and also produce a PIN_REPAIR task.
  if (blocked || (permissionsTask && !items?.length)) {
    return task('Проверьте права бота', 'Верните боту право отправлять сообщения в чат', blocked?.publicationId);
  }
  if (failed) return task('Не удалось проверить доставку', 'Открыть сообщения в чате');
  if (!issues.length) return null;
  return <>
    {issues.slice(0, all ? issues.length : 1).map(item => task(
      item.delivery.status === 'FAILED' ? 'Не удалось отправить сообщение' : 'Проверьте, есть ли сообщение в чате',
      messageLabel(item, games), item.publicationId,
    ))}
    {issues.length > 1 && <button aria-expanded={all} onClick={() => setAll(!all)}>
      {all ? 'Свернуть сообщения' : 'Ещё сообщений с ошибками · ' + (issues.length - 1)}
    </button>}
  </>;
}

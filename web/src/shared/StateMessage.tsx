import { Icon } from './Icon';

export function StateMessage({ kind, title, action }: {
  kind: 'loading' | 'empty' | 'error';
  title: string;
  action?: { label: string; onClick: () => void };
}) {
  return (
    <div className="state-message" data-kind={kind}>
      <span className="state-icon" aria-hidden="true">
        {kind === 'loading' ? <span className="spinner" /> : (
          <Icon name={kind === 'error' ? 'alert' : 'calendar'} size={25} />
        )}
      </span>
      <p role={kind === 'error' ? 'alert' : 'status'}>{title}</p>
      {action && <button className="action" type="button" onClick={action.onClick}>{action.label}</button>}
    </div>
  );
}

import { useId, useLayoutEffect, useRef, useState } from 'react';

type Props = {
  label: string;
  name: string;
  options: string[];
  emptyLabel?: string;
  required?: boolean;
  defaultValue?: string;
  value?: string;
  onChange?: (value: string) => void;
  'aria-invalid'?: boolean;
  'aria-describedby'?: string;
};

export function ComboBox({ label, options, emptyLabel, defaultValue = '', value, onChange, ...props }: Props) {
  const id = useId();
  const list = id + '-list';
  const [local, setLocal] = useState(defaultValue);
  const current = value ?? local;
  const [query, setQuery] = useState<string>();
  const [active, setActive] = useState(-1);
  const menu = useRef<HTMLUListElement>(null);
  const hasOptions = !!emptyLabel || options.length > 0;
  const matches = query ? options.filter(name => name.toLocaleLowerCase('ru').includes(query))
    : emptyLabel ? ['', ...options] : options;
  const open = query !== undefined && matches.length > 0;
  useLayoutEffect(() => {
    const element = menu.current;
    const control = element?.parentElement;
    if (!element || !control) return;
    const position = () => {
      const viewport = window.visualViewport;
      const bounds = control.getBoundingClientRect();
      const above = bounds.top - (viewport?.offsetTop ?? 0);
      const below = (viewport?.height ?? window.innerHeight) - above - bounds.height;
      element.classList.toggle('above', below < element.offsetHeight + 8 && above > below);
    };
    position();
    window.visualViewport?.addEventListener('resize', position);
    return () => window.visualViewport?.removeEventListener('resize', position);
  }, [open, matches.length]);

  function show(filter?: string) {
    setActive(-1);
    setQuery(filter);
  }

  function change(text: string, typing = false) {
    if (value === undefined) setLocal(text);
    onChange?.(text);
    const filter = text.trim().toLocaleLowerCase('ru');
    show(typing && filter && !options.includes(text) ? filter : undefined);
  }

  return <div className="cap-field">
    <label htmlFor={id}>{label}</label>
    <div className="cap-control" onBlur={event => {
      if (!event.currentTarget.contains(event.relatedTarget)) show();
    }} onKeyDown={event => {
      if (event.key === 'ArrowDown' || event.key === 'ArrowUp') {
        event.preventDefault();
        if (!open) return show('');
        const index = event.key === 'ArrowDown' ? (active + 1) % matches.length
          : active <= 0 ? matches.length - 1 : active - 1;
        setActive(index);
        menu.current?.children[index]?.scrollIntoView({ block: 'nearest' });
      } else if (open && event.key === 'Enter' && matches[active] !== undefined) {
        event.preventDefault();
        change(matches[active]);
      } else if (open && event.key === 'Escape') {
        event.preventDefault();
        show();
      }
    }}>
      <input {...props} id={id} role="combobox" autoComplete="off" aria-autocomplete="list"
        aria-expanded={open} aria-controls={open ? list : undefined}
        aria-activedescendant={open && active >= 0 ? list + active : undefined}
        pattern={props.required ? '.*\\S.*' : undefined} value={current}
        placeholder={emptyLabel ?? (hasOptions ? 'Выберите или введите' : 'Введите название')}
        onClick={() => show('')} onChange={event => change(event.target.value, true)} />
      {hasOptions && <button type="button" className="cap-trigger" tabIndex={-1} title={'Варианты · ' + label}
        aria-expanded={open} onClick={event => {
          event.currentTarget.focus({ preventScroll: true });
          show(open ? undefined : '');
        }}>
        <svg width="18" height="18" viewBox="0 0 18 18" aria-hidden="true">
          <path d="m4 7 5 5 5-5" fill="none" stroke="currentColor" strokeWidth="2" strokeLinecap="round" />
        </svg>
      </button>}
      {open && <ul id={list} ref={menu} className="cap-options" role="listbox" title={'Варианты · ' + label}
        onMouseDown={event => event.preventDefault()}>
        {matches.map((name, i) => <li key={name} id={list + i} role="option" aria-selected={current === name}
          className={i === active ? 'active' : undefined} onClick={() => change(name)}>
          {name || emptyLabel}
        </li>)}
      </ul>}
    </div>
  </div>;
}

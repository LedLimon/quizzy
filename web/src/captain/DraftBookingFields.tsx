import { useId } from 'react';
import type { DraftBookingForm, Errors } from './form';

export function DraftBookingFields({ value, change, errors, showAcceptance, minToBook }: {
  value: DraftBookingForm;
  change: (value: DraftBookingForm) => void;
  errors: Errors;
  showAcceptance: boolean;
  minToBook?: number;
}) {
  const id = useId();
  return <>
    <label className="cap-check">
      <input type="checkbox" checked={value.bookingConfirmed}
        onChange={event => change({ ...value, bookingConfirmed: event.target.checked, acceptBelowMinimum: false })} />
      Бронь подтверждена
    </label>
    {value.bookingConfirmed && <>
      <label>Подтверждено мест
        <input inputMode="numeric" placeholder="Без фиксированного числа" value={value.confirmedSeats}
          aria-invalid={!!errors.confirmedSeats} aria-describedby={errors.confirmedSeats ? id + '-seats' : undefined}
          onChange={event => change({ ...value, confirmedSeats: event.target.value, acceptBelowMinimum: false })} />
      </label>
      {errors.confirmedSeats && <p className="cap-error" id={id + '-seats'}>{errors.confirmedSeats}</p>}
      {showAcceptance && <>
        <label className="cap-check">
          <input type="checkbox" checked={value.acceptBelowMinimum} aria-invalid={!!errors.acceptBelowMinimum}
            aria-describedby={errors.acceptBelowMinimum ? id + '-minimum' : undefined}
            onChange={event => change({ ...value, acceptBelowMinimum: event.target.checked })} />
          {minToBook === undefined ? 'Согласен на меньший состав, если мест меньше минимума' :
            `Согласен на состав меньше минимума (${minToBook})`}
        </label>
        {errors.acceptBelowMinimum && <p className="cap-error" id={id + '-minimum'}>{errors.acceptBelowMinimum}</p>}
      </>}
    </>}
  </>;
}

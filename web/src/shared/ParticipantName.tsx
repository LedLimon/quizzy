import type { Schema } from '../api/client';

export function ParticipantName({ displayName, memberId }: Pick<Schema['Participant'], 'displayName' | 'memberId'>) {
  return <>{displayName}{memberId === null && <small> · легионер</small>}</>;
}

import type { operations } from "./api";

type Card = operations["getGame"]["responses"][200]["content"]["application/json"];
type Save = operations["saveResult"]["requestBody"]["content"]["application/json"];
type Leave = operations["leaveGame"]["parameters"]["query"];
type Draft = operations["createDraft"]["requestBody"]["content"]["application/json"];

const prebooked: Draft = {
  fields: {
    title: "Кино", startsAt: "2026-12-24T17:00:00Z", minToBook: 4, capacity: 8,
    bookingStatus: "CONFIRMED", confirmedSeats: 6,
  },
  joinCreator: false,
};

declare const card: Card;
const result = card.game.result;
const save: Save = {
  expectedVersion: result?.version ?? 0,
  score: result?.score ?? null,
  place: result?.place ?? null,
  totalTeams: result?.totalTeams ?? null,
  attendedRegistrationIds: result?.attendedRegistrationIds
    ?? card.snapshot?.lineup.main.map(p => p.registrationId)
    ?? [],
};

const zeroScore: Save = { ...save, score: 0, place: null, totalTeams: null };
// @ts-expect-error Missing a nullable field must not silently erase its value.
const missingScore: Save = { expectedVersion: 0, place: 1, totalTeams: 2, attendedRegistrationIds: [] };
// @ts-expect-error Leaving always targets a specific registration.
const missingId: Leave = {};

const registration = card.game.myRegistration;
if (registration?.status === "WAITLIST") {
  const position: number = registration.position;
  // @ts-expect-error Promotion preserves the registration ID, so ID alone is insufficient.
  const missingState: Leave = { registrationId: registration.registrationId };
  const query: Leave = {
    registrationId: registration.registrationId,
    expectedStatus: registration.status,
    expectedWarnBeforeLeave: card.game.actions.warnBeforeLeave,
  };
}

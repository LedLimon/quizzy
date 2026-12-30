import type { operations } from "./api";

type Post = operations["listPublications"]["responses"][200]["content"]["application/json"]["items"][number];
type Repair = operations["repairPublication"];
type Decision = NonNullable<Repair["requestBody"]>["content"]["application/json"];
declare const post: Post;
const repairPath: Repair["parameters"]["path"] = {teamId: post.teamId, publicationId: post.publicationId};
// @ts-expect-error A team alone does not identify a publication.
const missingPublication: Repair["parameters"]["path"] = {teamId: post.teamId};
if (post.delivery.review) {
  const found: Decision = {...post.delivery.review, decision: "FOUND", messageId: 54};
  const absent: Decision = {...post.delivery.review, decision: "ABSENT"};
  // @ts-expect-error A found message needs its number.
  const incomplete: Decision = {...post.delivery.review, decision: "FOUND"};
}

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
type Edit = operations["editGame"]["requestBody"]["content"]["application/json"];
if (card.management?.inactiveCreator) {
  const clear: Edit = { expectedVersion: card.game.version, fields: {}, clearInactiveCreator: true };
  // @ts-expect-error The action cannot opt somebody in.
  const invalidClear: Edit = { ...clear, clearInactiveCreator: false };
}
const availableSeats: number = card.game.roster.availableSeats;
const canWaitlist: boolean = card.game.roster.canWaitlist;
type Offer = operations["listSeatOffers"]["responses"][200]["content"]["application/json"]["items"][number];
type Answer = operations["answerSeatOffer"]["requestBody"]["content"]["application/json"];
declare const offer: Offer;
const offerPath: operations["passSeatOffer"]["parameters"]["path"] = {
  teamId: card.game.teamId, gameId: card.game.gameId, offerId: offer.offerId,
};
const accept: Answer = { answer: "ACCEPT" };
// @ts-expect-error Passing requires a separate captain operation.
const passAsPlayer: Answer = { answer: "PASS" };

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

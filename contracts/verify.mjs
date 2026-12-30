import assert from "node:assert/strict";
import { readFileSync, readdirSync } from "node:fs";
import SwaggerParser from "@apidevtools/swagger-parser";
import Ajv from "ajv/dist/2020.js";
import addFormats from "ajv-formats";
import { parse } from "yaml";

const api = await SwaggerParser.validate(parse(readFileSync("openapi.yaml", "utf8")));
const ajv = new Ajv({ allErrors: true, strict: true, strictRequired: false });
addFormats(ajv);
for (const schema of Object.values(api.components.schemas)) {
  ajv.compile(schema);
  for (const key of Object.keys(schema.properties ?? {})) assert.match(key, /^[a-z][a-zA-Z0-9]*$/);
}

const files = new Map();
const checked = new Set();
function checkMedia(media) {
  if (!media || checked.has(media)) return;
  checked.add(media);
  const validate = ajv.compile(media.schema);
  for (const [name, example] of Object.entries(media.examples ?? {})) {
    const path = `./examples/${name}.json`;
    assert.equal(example.externalValue, path);
    const value = JSON.parse(readFileSync(path, "utf8"));
    assert(validate(value), `${path}: ${ajv.errorsText(validate.errors)}`);
    files.set(name, value);
  }
}

const operations = new Set();
for (const path of Object.values(api.paths)) {
  for (const [verb, operation] of Object.entries(path)) {
    if (verb === "parameters") continue;
    const { operationId, parameters = [], requestBody, responses } = operation;
    assert(operationId && !operations.has(operationId), operationId);
    operations.add(operationId);
    assert(responses[500], operationId);
    if (verb !== "get") {
      assert(parameters.some(p => p.in === "header" && p.name === "Idempotency-Key" && p.required), operationId);
      assert(responses[409], operationId);
    }
    checkMedia(requestBody?.content["application/json"]);
    for (const response of Object.values(responses)) checkMedia(response.content?.["application/json"]);
  }
}
assert.deepEqual(readdirSync("examples").sort(), [...files.keys()].map(n => n + ".json").sort());

// Ограничения между полями и между запросом и снимком выходят за рамки JSON Schema.
const confirmed = files.get("confirmed-edit");
const published = files.get("game").game;
assert.equal(confirmed.confirmedStartsAt, published.conditions.startsAt);
assert.equal(confirmed.expectedVersion, published.version);
const snapshot = files.get("archived-game").snapshot;
const ids = new Set([...snapshot.lineup.main, ...snapshot.lineup.waitlist].map(p => p.registrationId));
function validResult(value) {
  return (value.place === null || value.totalTeams === null || value.place <= value.totalTeams)
    && value.attendedRegistrationIds.every(id => ids.has(id));
}
for (const [name, value] of files) {
  if ("attendedRegistrationIds" in value) assert(validResult(value), name);
}

const first = files.get("save-first");
const edit = files.get("save-edit");
const saved = files.get("result");
assert.equal(first.expectedVersion, 0);
assert.equal(edit.expectedVersion, 1);
assert.equal(saved.version, edit.expectedVersion + 1);
assert.equal(first.attendedRegistrationIds.length, 7);
assert.equal(first.totalTeams, null);
assert.equal(saved.attendedRegistrationIds.length, 8);
assert(saved.attendedRegistrationIds.includes(snapshot.lineup.waitlist[0].registrationId));
for (const field of ["score", "place", "totalTeams", "attendedRegistrationIds"]) {
  assert.deepEqual(edit[field], saved[field], field);
}
assert.deepEqual(files.get("no-result").snapshot, snapshot);
assert.deepEqual(files.get("archive").items[0].result, saved);
assert.deepEqual(files.get("archived-game").game.result, saved);
assert.equal(files.get("no-result").game.result, null);
assert.deepEqual(files.get("zero-attendance").attendedRegistrationIds, []);
assert.equal(files.get("zero-score").score, 0);
const late = files.get("late-waitlist");
assert.deepEqual(late.roster, { mainCount: 7, capacity: 6, waitingCount: 1, availableSeats: 0, canWaitlist: true });
assert.equal(late.registration.status, "WAITLIST");
assert.equal(late.registration.position, 1);
assert.equal(files.get("waitlist").registration.position, 1);
assert.equal(files.get("last-seat").roster.mainCount, files.get("waitlist").roster.capacity);
assert.equal(files.get("left").roster.waitingCount, 0);
assert.equal(files.get("offer-declined").roster.availableSeats, 0);
assert.equal(files.get("offer-declined").roster.canWaitlist, true);
assert.equal(files.get("games").items[1].roster.availableSeats, 4);
const offers = files.get("seat-offers").items;
assert.equal(new Set(offers.map(o => o.offerId)).size, offers.length);
assert.equal(offers[1].guestName, offers[2].guestName);
assert.notEqual(offers[1].responsibleId, offers[2].responsibleId);
assert.equal(offers[1].canRespond, false);
assert.equal(offers[2].canAccept, true);
for (const [name, offer, status] of [
  ["offer-accepted", offers[2], "MAIN"],
  ["offer-declined", offers[2], "LEFT"],
  ["offer-passed", offers[0], "LEFT"],
]) {
  const { registration } = files.get(name);
  assert.equal(registration.registrationId, offer.registrationId);
  assert.equal(registration.status, status);
}
const validateAnswer = ajv.compile(api.components.schemas.SeatOfferAnswer);
assert(!validateAnswer({ answer: "PASS" }));
assert(!validateAnswer({ answer: "ACCEPT", memberId: offers[0].responsibleId }));
assert.equal(files.get("publish").expectedPreviewVersion, files.get("preview").previewVersion);
const preview = files.get("preview");
const selection = files.get("preview-request").drafts;
const publication = files.get("published");
assert.equal(preview.scope, "SELECTED_DRAFTS");
assert.equal(files.get("legacy-preview").scope, undefined);
const validatePreview = ajv.compile(api.components.schemas.Preview);
assert(!validatePreview({ ...preview, games: files.get("legacy-preview").games }));
assert(!validatePreview({ ...preview, pinSize: undefined }));
assert.deepEqual(files.get("publish").drafts, selection);
assert.deepEqual(preview.games.map(({gameId, version}) => ({gameId, expectedVersion: version})), selection);
assert(preview.games.every(game => game.status === "DRAFT" && game.teamId === preview.teamId));
assert.equal(preview.pinSize.used, preview.pinSize.format === "text" ? preview.pinText.length : [...preview.pinText].length);
assert.deepEqual(publication.gameIds, selection.map(draft => draft.gameId));
assert.equal(publication.delivery.format, preview.pinSize.format);
assert.equal(publication.delivery.status, "PENDING");
const [unknown, earlier] = files.get("publications").items;
assert.equal(unknown.publicationId, publication.publicationId);
assert.notEqual(earlier.publicationId, publication.publicationId);
assert.equal(earlier.delivery.status, "DELIVERED");
assert(!earlier.gameIds.some(id => publication.gameIds.includes(id)));
const validateRecord = ajv.compile(api.components.schemas.PublicationRecord);
assert(validateRecord(publication));
assert(!validateRecord(files.get("legacy-published")));
assert(!validateRecord({ ...publication, gameIds: [...publication.gameIds, ...publication.gameIds] }));
assert(!validateRecord({ ...unknown, delivery: { ...unknown.delivery, review: undefined } }));
assert(!validateRecord({ ...publication, delivery: { ...publication.delivery, review: unknown.delivery.review } }));
const validateDecision = ajv.compile(api.components.schemas.PinDecision);
for (const name of ["found", "absent"]) {
  const {jobId, attempt} = files.get(name);
  assert.deepEqual({jobId, attempt}, unknown.delivery.review);
}
assert(!validateDecision({ ...files.get("absent"), messageId: 10 }));
assert(!validateDecision({ ...files.get("found"), messageId: 0 }));
assert(!validateDecision({ ...files.get("found"), attempt: -1 }));
assert(!validateDecision({ ...files.get("found"), jobId: undefined }));
assert.equal(files.get("repairing").publicationId, unknown.publicationId);
assert.equal(files.get("repairing").delivery.messageId, files.get("found").messageId);
assert.equal(files.get("repairing").delivery.status, "PENDING");
const validateDraft = ajv.compile(api.components.schemas.CreateDraft);
const manual = files.get("prebooked-manual");
for (const change of [
  { bookingStatus: "REQUESTED" }, { bookingStatus: "NOT_REQUESTED" }, { bookingStatus: undefined },
  { confirmedSeats: 0 }, { confirmedSeats: 1.5 },
]) {
  assert(!validateDraft({ ...manual, fields: { ...manual.fields, ...change } }), JSON.stringify(change));
}
const validateEdit = ajv.compile(api.components.schemas.EditGame);
const correction = files.get("clear-inactive-creator");
const inactive = files.get("inactive-creator");
assert.equal(inactive.gameId, selection[0].gameId);
assert.equal(correction.expectedVersion, selection[0].expectedVersion);
assert(!validateEdit({ ...correction, clearInactiveCreator: false }));
assert(!validateEdit({ ...confirmed, clearInactiveCreator: true }));
assert(!ajv.compile(api.components.schemas.Error)({ ...inactive, gameId: undefined }));
assert(validateEdit({ expectedVersion: 1, fields: { confirmedSeats: 6 } }));
assert(!validateEdit({ ...confirmed, fields: { confirmedSeats: 6 } }));
const validateCard = ajv.compile(api.components.schemas.GameDetail);
const cancelled = files.get("cancelled-game");
assert(!validateCard({ ...cancelled, game: { ...cancelled.game, result: saved } }));
assert(!validateCard({ ...cancelled, snapshot: null }));

const validateSave = ajv.compile(api.components.schemas.SaveResult);
for (const change of [
  { score: -1 }, { place: 0 }, { totalTeams: 0 }, { totalTeams: 1.5 },
  { expectedVersion: -1 }, { place: 3, totalTeams: 2 }, { score: undefined },
  { attendedRegistrationIds: [files.get("last-seat").registration.registrationId] },
  { attendedRegistrationIds: [...first.attendedRegistrationIds, first.attendedRegistrationIds[0]] },
]) {
  const invalid = { ...first, ...change };
  assert(!(validateSave(invalid) && validResult(invalid)), JSON.stringify(change));
}
console.log(`OpenAPI ${api.openapi}: ${operations.size} operations, ${files.size} examples`);

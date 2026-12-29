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
assert.equal(files.get("waitlist").registration.position, 1);
assert.equal(files.get("last-seat").roster.mainCount, files.get("waitlist").roster.capacity);
assert.equal(files.get("left").roster.waitingCount, 0);
assert.equal(files.get("publish").expectedPreviewVersion, files.get("preview").previewVersion);
const validateDraft = ajv.compile(api.components.schemas.CreateDraft);
const manual = files.get("prebooked-manual");
for (const change of [
  { bookingStatus: "REQUESTED" }, { bookingStatus: "NOT_REQUESTED" }, { bookingStatus: undefined },
  { confirmedSeats: 0 }, { confirmedSeats: 1.5 },
]) {
  assert(!validateDraft({ ...manual, fields: { ...manual.fields, ...change } }), JSON.stringify(change));
}
const validateEdit = ajv.compile(api.components.schemas.EditGame);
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

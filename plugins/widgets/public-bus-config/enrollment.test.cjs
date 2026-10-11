const test = require('node:test');
const assert = require('node:assert/strict');
const { readFileSync } = require('node:fs');
const { runInNewContext } = require('node:vm');
const { webcrypto, createHash } = require('node:crypto');

function widget() {
  let Widget;
  runInNewContext(readFileSync(`${__dirname}/public-bus-config.js`, 'utf8'), {
    HTMLElement: class { attachShadow() {} },
    window: { XACT: { registerWidget(_meta, type) { Widget = type; } } },
    crypto: webcrypto, TextEncoder,
  });
  const instance = new Widget();
  instance.permissions = { read: true, manage: true };
  instance.enrollmentDraft = { id: 'phone_james' };
  instance.render = () => {};
  instance.refresh = async () => {};
  return instance;
}

test('operator generates a random token and sends only its hash', async () => {
  const app = widget();
  let sent;
  app.request = async (op, payload, write) => { sent = { op, payload, write }; };
  await app.enrollPhone();
  assert.equal(sent.op, 'enroll_reporter');
  assert.equal(sent.write, true);
  assert.match(app.enrollmentCredential.token, /^[0-9a-f]{64}$/);
  assert.equal(sent.payload.token_hash, createHash('sha256').update(app.enrollmentCredential.token).digest('hex'));
  assert.equal(sent.payload.token, undefined);
  assert.equal(sent.payload.vehicle_id, undefined);
  assert.equal(app.pendingEnrollment, null);
});

test('lost responses retry the same token, payload and request ID', async () => {
  const app = widget();
  const calls = [];
  app.request = async (op, payload, write, requestId) => {
    calls.push({ payload, requestId });
    if (calls.length === 1) throw new Error('Connection lost; retry enrollment.');
  };
  await app.enrollPhone();
  assert.equal(app.enrollmentCredential, null);
  assert.equal(app.error, true);
  const pendingToken = app.pendingEnrollment.token;
  await app.enrollPhone();
  assert.deepEqual(calls[0], calls[1]);
  assert.equal(app.enrollmentCredential.token, pendingToken);
});

test('read permission alone cannot enroll or display credentials', async () => {
  const app = widget();
  app.permissions.manage = false;
  app.request = async () => { throw new Error('must not send'); };
  app.enrollmentCredential = { id: 'phone', token: 'secret' };
  await app.enrollPhone();
  const html = app.driverPanel(false);
  assert.equal(html.includes('secret'), false);
  assert.equal(html.includes('data-action="enroll-phone"'), false);
});


test('phone enrollment has no bus allocation, while assignment bus stays editable', () => {
  const app = widget();
  app.status = { reporters: [{ id: 'phone_james', enabled: true }], assignments: [] };
  const html = app.driverPanel(true);
  assert.equal(html.includes('data-enrollment="vehicle_id"'), false);
  assert.match(html, /data-assignment="vehicle_id"/);
  const busInput = html.match(/<input data-assignment="vehicle_id"[^>]*>/)[0];
  assert.doesNotMatch(busInput, /readonly/);
});

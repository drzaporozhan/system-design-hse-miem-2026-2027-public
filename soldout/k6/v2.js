import http from 'k6/http';
import { scenario } from 'k6/execution';
import { Counter, Rate, Trend } from 'k6/metrics';
import { BASE_URL, uuid } from './lib.js';

const event = __ENV.V2_EVENT_ID || '10000000-0000-4000-8000-000000000004';
const rate = Number(__ENV.V2_RATE || '5');
const seconds = Number(__ENV.V2_SECONDS || '180');
const planned = rate * seconds;
const requireStep = __ENV.V2_REQUIRE_STEP !== '0';
if (!Number.isInteger(rate) || !Number.isInteger(seconds) || rate <= 0 || seconds <= 0 || planned > 2000) {
  throw new Error('нужны целые V2_RATE и V2_SECONDS, от 1 до 2000 итераций');
}

const started = new Counter('v2_started');
const requests = new Counter('v2_requests');
const paid = new Counter('v2_paid');
const firstStep = new Counter('v2_paid_first_step');
const serverError = new Rate('v2_http_5xx');
const conflict = new Rate('v2_hold_conflicts');
const unexpected = new Rate('v2_unexpected');
const duration = new Trend('v2_step_ms', true);

export const options = {
  scenarios: { v2: { executor: 'constant-arrival-rate', rate, timeUnit: '1s', duration: `${seconds}s`, preAllocatedVUs: 16, maxVUs: 32, gracefulStop: '10s' } },
  summaryTrendStats: ['avg', 'p(50)', 'p(95)', 'p(99)', 'max'],
  thresholds: {
    dropped_iterations: ['count==0'],
    v2_started: [`count==${planned}`],
    v2_paid: ['count>0'],
    v2_http_5xx: ['rate==0'],
    v2_unexpected: ['rate==0'],
    'v2_requests{step:join}': ['count>0'],
    'v2_requests{step:hold}': ['count>0'],
    'v2_requests{step:order}': ['count>0'],
    'v2_requests{step:pay}': ['count>0'],
    'v2_step_ms{step:join}': ['p(99)>=0'],
    'v2_step_ms{step:hold}': ['p(95)<=150', 'p(99)<=300'],
    'v2_step_ms{step:order}': ['p(95)<=150', 'p(99)<=300'],
    'v2_step_ms{step:pay}': ['p(95)<=600', 'p(99)<=1000'],
    ...(requireStep ? {
      'v2_paid{sector:hot}': ['count>=101'],
      'v2_paid_first_step{sector:hot}': ['count>0'],
    } : {}),
  },
};

function post(step, path, body, headers = {}) {
  const res = http.post(`${BASE_URL}${path}`, body === null ? null : JSON.stringify(body), {
    headers: { 'Content-Type': 'application/json', ...headers },
    tags: { name: step },
    timeout: '5s',
  });
  requests.add(1, { step });
  serverError.add(res.status >= 500 && res.status <= 599, { step });
  return res;
}

function json(res) {
  try { return res.json(); } catch (_) { return {}; }
}

function record(step, res, valid, expectedConflict = false) {
  unexpected.add(!valid && !expectedConflict, { step });
  if (valid) duration.add(res.timings.duration, { step });
  if (!valid && !expectedConflict) console.warn(JSON.stringify({ step, status: res.status, error: res.error || res.body }));
  return valid;
}

export default function () {
  const index = scenario.iterationInTest;
  const sector = index % 2 === 0 ? 'hot' : 'other';
  const seatId = (sector === 'hot' ? 1 : 1001) + Math.floor(index / 2);
  const userId = uuid();
  started.add(1);

  const join = post('join', `/v1/events/${event}/queue/join`, { user_id: userId });
  const token = json(join).token;
  if (!record('join', join, join.status === 200 && typeof token === 'string' && token.length > 0)) return;

  const hold = post('hold', '/v1/holds', { event_id: event, seat_id: seatId, user_id: userId }, { 'X-Admission-Token': token });
  const held = json(hold);
  const conflictCode = held.code || (held.error && held.error.code);
  const expectedConflict = hold.status === 409 && ['seat_held', 'seat_sold'].includes(conflictCode);
  conflict.add(expectedConflict);
  if (!record('hold', hold, hold.status === 201 && Boolean(held.id) && Number.isSafeInteger(held.price_minor) && held.price_minor > 0, expectedConflict)) return;

  const order = post('order', '/v1/orders', { hold_ids: [held.id], user_id: userId }, { 'Idempotency-Key': uuid() });
  const ordered = json(order);
  if (!record('order', order, order.status === 201 && Boolean(ordered.id) && ordered.amount_minor === held.price_minor)) return;

  const traceId = uuid().replace(/-/g, '');
  const spanId = uuid().replace(/-/g, '').slice(0, 16);
  const payment = post('pay', `/v1/orders/${ordered.id}/pay`, null, {
    'Idempotency-Key': `pay-${ordered.id}`, traceparent: `00-${traceId}-${spanId}-01`,
  });
  const confirmed = json(payment);
  console.log(JSON.stringify({ trace_id: traceId, order_id: ordered.id, sector, price_minor: held.price_minor, status: payment.status, ms: payment.timings.duration }));
  if (!record('pay', payment, payment.status === 200 && confirmed.status === 'paid' && confirmed.amount_minor === held.price_minor)) return;
  paid.add(1, { sector });
  firstStep.add(held.price_minor === 220000 ? 1 : 0, { sector });
}

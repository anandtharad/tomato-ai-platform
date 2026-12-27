-- One atomic decision: request rate, then budget. A team's month and the platform's
-- day are both kept this way. Every key belongs to one team, or to the platform.
-- KEYS: 1 budget (hash)  2 hold expiries (zset)  3 hold amounts (hash)
--       4 rate log (zset), only when there is a rate
-- ARGV: 1 rpm (0 none)  2 request id  3 est micro-INR  4 est tokens  5 budget micro-INR (-1 none)
--       6 token budget (-1 none)  7 hard stop  8 hold ttl ms  9 period ttl s
--       10 '1' if the balance must come from the ledger, '0' if there is none, '' to leave it
--
-- A balance that came from the ledger says so ('led'). One without that mark is unknown:
-- Redis may have lost it. Nothing is admitted against it until it has been rebuilt.
-- Asking again for a request that is already held changes the hold and counts
-- nothing twice. That makes a lost reply harmless, and lets a request raise its
-- hold before it does something dearer than planned.
local t = redis.call('TIME')
local now = t[1] * 1000 + math.floor(t[2] / 1000)
local rpm, id = tonumber(ARGV[1]), ARGV[2]
local est, est_tok = tonumber(ARGV[3]), tonumber(ARGV[4])
if ARGV[10] ~= '' then
  local led = redis.call('HEXISTS', KEYS[1], 'led')
  if ARGV[10] == '1' and led == 0 then return {'cold', 0, 0, 0, 0} end
  if ARGV[10] == '0' and led == 1 then redis.call('HDEL', KEYS[1], 'led') end
end

local held, held_tok = 0, 0
local mine = redis.call('HGET', KEYS[3], id)
if mine then
  local a, b = string.match(mine, '^(%d+):(%d+)$')
  held, held_tok = tonumber(a), tonumber(b)
end

-- Sliding log: never more than rpm requests in ANY 60 seconds.
local left = 0
if rpm > 0 then
  redis.call('ZREMRANGEBYSCORE', KEYS[4], '-inf', now - 60000)
  local used = redis.call('ZCARD', KEYS[4])
  if used >= rpm and not mine then
    local oldest = redis.call('ZRANGE', KEYS[4], 0, 0, 'WITHSCORES')
    local wait = 60000
    if oldest[2] then wait = tonumber(oldest[2]) + 60000 - now end
    return {'rate', wait, 0, 0, 0}
  end
  left = math.max(0, rpm - used)
end

-- A hold nobody settled belongs to a gateway that died, perhaps after a provider had
-- answered. The estimate is charged in its place, so no spending goes missing. If
-- the real cost turns up late, settle.lua corrects it.
for _, old in ipairs(redis.call('ZRANGEBYSCORE', KEYS[2], '-inf', now)) do
  local v = redis.call('HGET', KEYS[3], old)
  if v and old ~= id then
    local a, b = string.match(v, '^(%d+):(%d+)$')
    redis.call('HINCRBY', KEYS[1], 'reserved', -a)
    redis.call('HINCRBY', KEYS[1], 'reserved_tok', -b)
    redis.call('HINCRBY', KEYS[1], 'spent', a)
    redis.call('HINCRBY', KEYS[1], 'tok', b)
    redis.call('HINCRBY', KEYS[1], 'requests', 1)
    redis.call('HDEL', KEYS[3], old)
    redis.call('HSET', KEYS[3], 'late:' .. old, v)
  end
  if old ~= id then redis.call('ZREM', KEYS[2], old) end
end

local h = redis.call('HMGET', KEYS[1], 'spent', 'reserved', 'tok', 'reserved_tok')
local spent, res = tonumber(h[1] or 0), tonumber(h[2] or 0) - held
local tok, res_tok = tonumber(h[3] or 0), tonumber(h[4] or 0) - held_tok

-- With nothing else in flight, a request may run on any remaining budget even if
-- its estimate does not fit; otherwise the last rupee could never be spent.
local function over(cap, s, r, e)
  return cap >= 0 and (s >= cap or (r > 0 and s + r + e > cap))
end
if ARGV[7] == '1' and (not mine or est > held or est_tok > held_tok) then
  if over(tonumber(ARGV[5]), spent, res, est) then return {'budget', 0, left, spent, res} end
  if over(tonumber(ARGV[6]), tok, res_tok, est_tok) then return {'tokens', 0, left, spent, res} end
end

if rpm > 0 and not mine then
  redis.call('ZADD', KEYS[4], now, id)
  redis.call('PEXPIRE', KEYS[4], 61000)
  left = left - 1
end
redis.call('HINCRBY', KEYS[1], 'reserved', est - held)
redis.call('HINCRBY', KEYS[1], 'reserved_tok', est_tok - held_tok)
redis.call('HSET', KEYS[3], id, string.format('%d:%d', est, est_tok))
redis.call('ZADD', KEYS[2], now + tonumber(ARGV[8]), id)
-- The keys outlive the period they count, so setting this when they are new is enough.
if not h[2] then redis.call('EXPIRE', KEYS[1], ARGV[9]) end
if res == 0 then for i = 2, 3 do redis.call('EXPIRE', KEYS[i], ARGV[9]) end end
return {'ok', 0, left, spent, res + est}

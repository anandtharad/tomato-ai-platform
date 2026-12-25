-- One atomic decision: request rate, then team budget, then the global cap.
-- KEYS: 1 rate log (zset)  2 budget (hash)  3 reservation expiries (zset)
--       4 reservation amounts (hash)  5 global spend today
-- ARGV: 1 rpm  2 request id  3 est micro-INR  4 est tokens  5 budget micro-INR (-1 none)
--       6 token budget (-1 none)  7 hard stop  8 reservation ttl ms  9 period ttl s  10 global cap (-1 none)
local t = redis.call('TIME')
local now = t[1] * 1000 + math.floor(t[2] / 1000)
local rpm = tonumber(ARGV[1])
local est, est_tok = tonumber(ARGV[3]), tonumber(ARGV[4])

-- Sliding log: never more than rpm requests in ANY 60 seconds.
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now - 60000)
local used = redis.call('ZCARD', KEYS[1])
if used >= rpm then
  local oldest = redis.call('ZRANGE', KEYS[1], 0, 0, 'WITHSCORES')
  local wait = 60000
  if oldest[2] then wait = tonumber(oldest[2]) + 60000 - now end
  return {'rate', wait, 0, 0, 0}
end

-- Release holds left behind by a gateway that died before settling.
for _, id in ipairs(redis.call('ZRANGEBYSCORE', KEYS[3], '-inf', now)) do
  local v = redis.call('HGET', KEYS[4], id)
  if v then
    local a, b = string.match(v, '^(%d+):(%d+)$')
    redis.call('HINCRBY', KEYS[2], 'reserved', -a)
    redis.call('HINCRBY', KEYS[2], 'reserved_tok', -b)
    redis.call('HDEL', KEYS[4], id)
  end
  redis.call('ZREM', KEYS[3], id)
end

local h = redis.call('HMGET', KEYS[2], 'spent', 'reserved', 'tok', 'reserved_tok')
local spent, res = tonumber(h[1] or 0), tonumber(h[2] or 0)
local tok, res_tok = tonumber(h[3] or 0), tonumber(h[4] or 0)

-- With nothing else in flight, a request may run on any remaining budget even if
-- its estimate does not fit; otherwise the last rupee could never be spent.
local function over(cap, s, r, e)
  return cap >= 0 and (s >= cap or (r > 0 and s + r + e > cap))
end
if ARGV[7] == '1' then
  if over(tonumber(ARGV[5]), spent, res, est) then return {'budget', 0, rpm - used, spent, res} end
  if over(tonumber(ARGV[6]), tok, res_tok, est_tok) then return {'tokens', 0, rpm - used, spent, res} end
end
local cap = tonumber(ARGV[10])
if cap >= 0 and tonumber(redis.call('GET', KEYS[5]) or 0) >= cap then return {'global', 0, rpm - used, spent, res} end

redis.call('ZADD', KEYS[1], now, ARGV[2])
redis.call('PEXPIRE', KEYS[1], 61000)
redis.call('HINCRBY', KEYS[2], 'reserved', est)
redis.call('HINCRBY', KEYS[2], 'reserved_tok', est_tok)
redis.call('HSET', KEYS[4], ARGV[2], string.format('%d:%d', est, est_tok))
redis.call('ZADD', KEYS[3], now + tonumber(ARGV[8]), ARGV[2])
for i = 2, 4 do redis.call('EXPIRE', KEYS[i], ARGV[9]) end
return {'ok', 0, rpm - used - 1, spent, res + est}

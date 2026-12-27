-- Give an unknown balance its figures from the ledger, once. Calls that are still running
-- get their holds back, so settling them works as if nothing had happened.
-- KEYS as admit.lua 1..3.  ARGV: 1 micro-INR  2 tokens  3 period ttl s  4 requests, then for each hold:
--       request id, micro-INR, tokens, ms it has left
if redis.call('HEXISTS', KEYS[1], 'led') == 1 then return 0 end -- another gateway was quicker
local h = redis.call('HMGET', KEYS[1], 'spent', 'tok', 'requests')
redis.call('HSET', KEYS[1], 'led', 1,
  'requests', string.format('%d', math.max(tonumber(h[3] or 0), tonumber(ARGV[4]))),
  'spent', string.format('%d', math.max(tonumber(h[1] or 0), tonumber(ARGV[1]))),
  'tok', string.format('%d', math.max(tonumber(h[2] or 0), tonumber(ARGV[2]))))
local t = redis.call('TIME')
local now = t[1] * 1000 + math.floor(t[2] / 1000)
for i = 5, #ARGV, 4 do
  local id = ARGV[i]
  if redis.call('HEXISTS', KEYS[3], id) == 0 then
    redis.call('HSET', KEYS[3], id, string.format('%d:%d', ARGV[i + 1], ARGV[i + 2]))
    redis.call('ZADD', KEYS[2], now + tonumber(ARGV[i + 3]), id)
    redis.call('HINCRBY', KEYS[1], 'reserved', ARGV[i + 1])
    redis.call('HINCRBY', KEYS[1], 'reserved_tok', ARGV[i + 2])
  end
end
for i = 1, 3 do redis.call('EXPIRE', KEYS[i], ARGV[3]) end
return 1

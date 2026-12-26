-- Replace a hold with the real cost, once. Every admitted request has a hold, so a
-- request without one has been settled already, and asking again changes nothing.
-- KEYS as admit.lua 1..3.  ARGV: 1 request id  2 micro-INR  3 tokens  4 period ttl s
--       5 whether it counts as a request
local late = 'late:' .. ARGV[1]
local v = redis.call('HGET', KEYS[3], ARGV[1])
if v then
  local a, b = string.match(v, '^(%d+):(%d+)$')
  redis.call('HINCRBY', KEYS[1], 'reserved', -a)
  redis.call('HINCRBY', KEYS[1], 'reserved_tok', -b)
  redis.call('HDEL', KEYS[3], ARGV[1])
  redis.call('ZREM', KEYS[2], ARGV[1])
else
  v = redis.call('HGET', KEYS[3], late)
  if not v then return 0 end
  local a, b = string.match(v, '^(%d+):(%d+)$') -- its estimate was charged when it expired
  redis.call('HINCRBY', KEYS[1], 'spent', -a)
  redis.call('HINCRBY', KEYS[1], 'tok', -b)
  redis.call('HINCRBY', KEYS[1], 'requests', -1)
  redis.call('HDEL', KEYS[3], late)
end
redis.call('HINCRBY', KEYS[1], 'spent', ARGV[2])
redis.call('HINCRBY', KEYS[1], 'tok', ARGV[3])
redis.call('HINCRBY', KEYS[1], 'requests', ARGV[5])
if redis.call('TTL', KEYS[1]) < 0 then redis.call('EXPIRE', KEYS[1], ARGV[4]) end
return 1

-- Replace a reservation with the real cost.
-- KEYS as admit.lua 2..5.  ARGV: 1 request id  2 micro-INR  3 tokens  4 period ttl s
local v = redis.call('HGET', KEYS[3], ARGV[1])
if v then
  local a, b = string.match(v, '^(%d+):(%d+)$')
  redis.call('HINCRBY', KEYS[1], 'reserved', -a)
  redis.call('HINCRBY', KEYS[1], 'reserved_tok', -b)
  redis.call('HDEL', KEYS[3], ARGV[1])
  redis.call('ZREM', KEYS[2], ARGV[1])
end
redis.call('HINCRBY', KEYS[1], 'spent', ARGV[2])
redis.call('HINCRBY', KEYS[1], 'tok', ARGV[3])
redis.call('HINCRBY', KEYS[1], 'requests', 1)
redis.call('EXPIRE', KEYS[1], ARGV[4])
redis.call('INCRBY', KEYS[4], ARGV[2])
redis.call('EXPIRE', KEYS[4], 172800)
return 1

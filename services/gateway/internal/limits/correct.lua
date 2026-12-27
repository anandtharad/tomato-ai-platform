-- Set a balance to what the ledger says, if it is still what the caller read and nothing
-- is running against it.
-- KEYS: 1 budget (hash)  ARGV: 1 micro-INR read  2 tokens read  3 micro-INR  4 tokens
local h = redis.call('HMGET', KEYS[1], 'spent', 'tok', 'reserved', 'led', 'reserved_tok')
if not h[4] or tonumber(h[5] or 0) ~= 0 or tonumber(h[1] or 0) ~= tonumber(ARGV[1]) or tonumber(h[2] or 0) ~= tonumber(ARGV[2]) or tonumber(h[3] or 0) ~= 0 then return 0 end
redis.call('HSET', KEYS[1], 'spent', ARGV[3], 'tok', ARGV[4])
return 1

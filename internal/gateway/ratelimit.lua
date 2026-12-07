local key = KEYS[1]
local capacity = tonumber(ARGV[1])
local period_ms = tonumber(ARGV[2])
local cost = tonumber(ARGV[3])

local t = redis.call('TIME')
local now_ms = tonumber(t[1]) * 1000 + math.floor(tonumber(t[2]) / 1000)

local data = redis.call('HMGET', key, 'tokens', 'ts')
local tokens = tonumber(data[1])
local ts = tonumber(data[2])

if tokens == nil or ts == nil then
    tokens = capacity
    ts = now_ms
else
    local elapsed = math.max(0, now_ms - ts)
    local refill = elapsed * capacity / period_ms
    tokens = math.min(capacity, tokens + refill)
    ts = now_ms
end

local allowed = 0
local retry_after_ms = 0

if tokens >= cost then
    tokens = tokens - cost
    allowed = 1
else
    retry_after_ms = math.ceil((cost - tokens) * period_ms / capacity)
end

redis.call('HSET', key, 'tokens', tostring(tokens), 'ts', tostring(ts))
redis.call('PEXPIRE', key, period_ms)

return {allowed, math.floor(tokens), retry_after_ms}

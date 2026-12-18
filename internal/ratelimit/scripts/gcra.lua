-- KEYS[1] = rl:{<policy>:<subject>}
-- ARGV[1] = T_us    emission interval, us per event   (period_us / rate)
-- ARGV[2] = tau_us  burst tolerance                   (T_us * burst)
-- ARGV[3] = cost
local T, tau, cost = tonumber(ARGV[1]), tonumber(ARGV[2]), tonumber(ARGV[3])
local t   = redis.call('TIME')
local now = t[1] * 1000000 + t[2]

local tat = tonumber(redis.call('GET', KEYS[1]))
if tat == nil or tat < now then tat = now end
if tat > now + tau then tat = now + tau end

local new_tat  = tat + T * cost
local allow_at = new_tat - tau

if now < allow_at then
  local remaining = math.floor((tau - (tat - now)) / T)
  if remaining < 0 then remaining = 0 end
  return {0, remaining, math.ceil(allow_at - now), math.ceil(tat - now)}
end

local ttl_ms = math.max(1, math.ceil((new_tat - now) / 1000))
redis.call('SET', KEYS[1], string.format('%d', new_tat), 'PX', ttl_ms)
local remaining = math.floor((tau - (new_tat - now)) / T)
return {1, remaining, 0, math.ceil(new_tat - now)}

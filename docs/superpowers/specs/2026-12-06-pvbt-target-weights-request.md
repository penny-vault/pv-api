# Request: save each batch's target weights in the snapshot

## Why

pv-api is adding a target-allocation endpoint for the native apps. The apps use it to size real orders for a user's account, whatever the account's value. They also get a push notification when the allocation changes.

Today the snapshot only records what was actually traded and held, and fills use whole shares (`math.Floor(amount / price)`). So the weights pv-api can reconstruct from a backtest differ slightly from what the strategy asked for, and the difference changes on every rebalance. That produces false "allocation changed" alerts, and orders sized from weights skewed by the backtest's account size.

## What we need

1. **A new table, one row per asset per batch**, holding the strategy's intended weights:
   - `batch_id` (joins to `batches` and `transactions`)
   - `ticker`
   - `figi` (composite FIGI)
   - `weight`: target position value divided by portfolio equity. Negative for shorts; can be above 1 for leverage.

2. **Each batch's rows are the complete target book after that batch**, not only the assets the batch touched:
   - `RebalanceTo` replaces the book with its members.
   - `Allocate(asset, w)` sets that asset to `w` and keeps every other target from the previous book.
   - `Liquidate(asset)` sets that asset to 0, or removes it.
   - `$CASH` is left out; it's the remainder (1 minus the sum).
   - When one batch calls `RebalanceTo` with several `Allocation`s, write whatever book is in effect at the end of the batch.

3. **Write rows for batches with no trades too**, such as "hold" batches where `RebalanceTo` re-confirmed the current targets. A batch that only places quantity-based `Order` calls, with no weights requested, can write no rows.

4. **Bump the snapshot schema version** (currently 9), and keep reading older snapshots as `FromSQLite` does today. pv-api checks for the table by name, so it works with snapshots from before and after the change.

5. **Also wanted, if it's cheap:** the same data for the predicted next batch. That would be a `predicted_targets` table alongside `predicted_transactions`/`predicted_holdings`, with the same columns minus `batch_id`. The apps place orders the evening before the trade date using `/prediction`, and target weights there would let them size those orders without the backtest's whole-share rounding.

## Not needed

Prices, quantities or justification in the new table; those are already in `transactions`.

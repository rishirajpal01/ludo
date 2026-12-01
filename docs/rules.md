# Rules

This server plays **classic four-colour Ludo**. Ludo has many house variants, so
this page states exactly which one is implemented. The rules live in
[`internal/game`](../internal/game/game.go); three of them are switches
(see [Configuration](../README.md#configuration)).

## Board

- 52 shared squares form a loop. Each colour enters at its own **start square**,
  13 squares apart: red 0, green 13, yellow 26, blue 39.
- Each token walks 51 loop squares (progress 0 to 50), then 6 squares of its
  colour's private **home column** (51 to 56), then **home** (57).
- A token in the **yard** (progress -1) has not entered the board yet.
- **Safe squares** are the four start squares plus the four star squares
  (8, 21, 34 and 47 squares around the loop). A token on a safe square cannot
  be captured, and tokens of different colours may share it.
- Home column squares are private: they can never be captured.

Two players sit on opposite colours (red and yellow); three players use red,
green and yellow; four players use all colours. Seats take turns in order.

## Turn

1. Roll the die.
2. If you rolled a **6**, you may bring a token out of the yard onto your start
   square. Without a 6 a yard token cannot move.
3. Otherwise pick any token that can move forward by the number rolled. If no
   token can move, the turn passes.
4. You roll again after: rolling a **6**, **capturing** a token, or bringing a
   token **home** (the last two are house rules, on by default).
5. **Three 6s in a row forfeit the turn**: the third 6 is not played and the
   turn passes.

## Moving and capturing

- Landing on a square holding opponent tokens **captures** them: they go back to
  their yard. This does not apply on safe squares.
- There are **no blockades**: tokens never block each other, and tokens of the
  same colour may stack. If several opponent tokens are stacked on the landing
  square, all of them are captured.
- A token needs the **exact roll** to reach home. Rolls that overshoot are not
  legal for that token.

## Winning

The first player to bring **all four tokens home** wins immediately.

## Disconnects, timeouts and forfeits

- Each turn has a timer (15 s by default). If it runs out the server plays for
  the player: it rolls, and moves a capturing token if there is one, otherwise
  the most advanced token.
- After 3 missed turns in a row (default) the player forfeits. A player who
  leaves or forfeits is out; if one player remains, they win.
- Reconnecting during a match resumes the same seat (`resume` message).
- If the game ends because everyone else is out, the last player standing wins by
  forfeit; the result screen says so instead of claiming the tokens are home.
- A match has a safety time limit (2 h by default). If it is reached, the player
  with the most tokens home wins, then the most progress.

## Variant choices

| Question | Choice here | Why |
|---|---|---|
| Need a 6 to leave the yard? | Yes (switch) | Most common rule |
| Extra roll on capture or reaching home? | Yes (switches) | Common house rule, keeps games lively |
| Three 6s | Turn is forfeited | Standard, stops runaway turns |
| Blockades (two tokens block a square) | No | Keeps the rule set small and the engine simple |
| Must capture if possible? | No | Player's choice |
| Must exactly roll to finish | Yes | Standard |

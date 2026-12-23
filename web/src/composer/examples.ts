// Example briefs offered on the home page. Each reaches people in the seeded
// data (checked against the seed with SQL), so a first try does not end with
// an empty audience.

export const EXAMPLES = [
  {
    label: 'Win back cart abandoners',
    brief:
      "Win back İstanbul shoppers who added something to their cart in the last 30 days but didn't buy. 20% off with code BACK20, friendly tone.",
  },
  {
    label: 'Thank recent buyers',
    brief:
      'Thank everyone in Ankara who bought something in the last 90 days and offer free shipping on their next order.',
  },
  {
    label: 'New arrivals for browsers',
    brief:
      'Women aged 25 to 40 who viewed a product page in the last 7 days. Let them know new arrivals are in.',
  },
  {
    label: 'Reactivate lapsed customers',
    brief:
      "People in İzmir who haven't bought anything in the last 180 days. A gentle we-miss-you note with 10% off.",
  },
] as const

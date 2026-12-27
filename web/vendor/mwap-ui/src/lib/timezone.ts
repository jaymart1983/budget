// Portable IANA timezone helpers and US address/ZIP -> IANA timezone inference.

export interface TimezoneOption {
	value: string;
	label: string;
}

export const COMMON_US_TIMEZONES: readonly TimezoneOption[] = [
	{ value: 'America/New_York', label: 'Eastern (America/New_York)' },
	{ value: 'America/Chicago', label: 'Central (America/Chicago)' },
	{ value: 'America/Denver', label: 'Mountain (America/Denver)' },
	{ value: 'America/Boise', label: 'Mountain — Boise (America/Boise)' },
	{ value: 'America/Phoenix', label: 'Arizona (America/Phoenix)' },
	{ value: 'America/Los_Angeles', label: 'Pacific (America/Los_Angeles)' },
	{ value: 'America/Anchorage', label: 'Alaska (America/Anchorage)' },
	{ value: 'Pacific/Honolulu', label: 'Hawaii (Pacific/Honolulu)' }
];

export const FALLBACK_IANA_TIMEZONES: readonly string[] = [
	'UTC',
	'America/Toronto',
	'America/Vancouver',
	'America/Edmonton',
	'America/Winnipeg',
	'America/Halifax',
	'America/Mexico_City',
	'America/Puerto_Rico',
	'America/Sao_Paulo',
	'Europe/London',
	'Europe/Dublin',
	'Europe/Paris',
	'Europe/Berlin',
	'Europe/Madrid',
	'Europe/Rome',
	'Europe/Amsterdam',
	'Europe/Stockholm',
	'Europe/Zurich',
	'Asia/Dubai',
	'Asia/Kolkata',
	'Asia/Singapore',
	'Asia/Hong_Kong',
	'Asia/Tokyo',
	'Asia/Seoul',
	'Australia/Sydney',
	'Australia/Melbourne',
	'Pacific/Auckland'
];

export function getSupportedTimezones(): string[] {
	try {
		const intlWithValues = Intl as unknown as {
			supportedValuesOf?: (key: 'timeZone') => string[];
		};
		if (typeof intlWithValues.supportedValuesOf === 'function') {
			const zones = intlWithValues.supportedValuesOf('timeZone');
			if (Array.isArray(zones) && zones.length > 0) {
				return zones;
			}
		}
	} catch {
		// Fall back to static list on older runtimes.
	}
	return [...FALLBACK_IANA_TIMEZONES];
}

const US_STATE_ABBR_TO_TZ: Record<string, string> = {
	AL: 'America/Chicago',
	AK: 'America/Anchorage',
	AZ: 'America/Phoenix',
	AR: 'America/Chicago',
	CA: 'America/Los_Angeles',
	CO: 'America/Denver',
	CT: 'America/New_York',
	DE: 'America/New_York',
	DC: 'America/New_York',
	FL: 'America/New_York',
	GA: 'America/New_York',
	HI: 'Pacific/Honolulu',
	ID: 'America/Boise',
	IL: 'America/Chicago',
	IN: 'America/New_York',
	IA: 'America/Chicago',
	KS: 'America/Chicago',
	KY: 'America/New_York',
	LA: 'America/Chicago',
	ME: 'America/New_York',
	MD: 'America/New_York',
	MA: 'America/New_York',
	MI: 'America/New_York',
	MN: 'America/Chicago',
	MS: 'America/Chicago',
	MO: 'America/Chicago',
	MT: 'America/Denver',
	NE: 'America/Chicago',
	NV: 'America/Los_Angeles',
	NH: 'America/New_York',
	NJ: 'America/New_York',
	NM: 'America/Denver',
	NY: 'America/New_York',
	NC: 'America/New_York',
	ND: 'America/Chicago',
	OH: 'America/New_York',
	OK: 'America/Chicago',
	OR: 'America/Los_Angeles',
	PA: 'America/New_York',
	PR: 'America/Puerto_Rico',
	RI: 'America/New_York',
	SC: 'America/New_York',
	SD: 'America/Chicago',
	TN: 'America/Chicago',
	TX: 'America/Chicago',
	UT: 'America/Denver',
	VT: 'America/New_York',
	VA: 'America/New_York',
	WA: 'America/Los_Angeles',
	WV: 'America/New_York',
	WI: 'America/Chicago',
	WY: 'America/Denver'
};

const US_STATE_NAME_TO_TZ: ReadonlyArray<readonly [string, string]> = [
	['district of columbia', 'America/New_York'],
	['new hampshire', 'America/New_York'],
	['new jersey', 'America/New_York'],
	['new mexico', 'America/Denver'],
	['new york', 'America/New_York'],
	['north carolina', 'America/New_York'],
	['north dakota', 'America/Chicago'],
	['puerto rico', 'America/Puerto_Rico'],
	['rhode island', 'America/New_York'],
	['south carolina', 'America/New_York'],
	['south dakota', 'America/Chicago'],
	['west virginia', 'America/New_York'],
	['alabama', 'America/Chicago'],
	['alaska', 'America/Anchorage'],
	['arizona', 'America/Phoenix'],
	['arkansas', 'America/Chicago'],
	['california', 'America/Los_Angeles'],
	['colorado', 'America/Denver'],
	['connecticut', 'America/New_York'],
	['delaware', 'America/New_York'],
	['florida', 'America/New_York'],
	['georgia', 'America/New_York'],
	['hawaii', 'Pacific/Honolulu'],
	['idaho', 'America/Boise'],
	['illinois', 'America/Chicago'],
	['indiana', 'America/New_York'],
	['iowa', 'America/Chicago'],
	['kansas', 'America/Chicago'],
	['kentucky', 'America/New_York'],
	['louisiana', 'America/Chicago'],
	['maine', 'America/New_York'],
	['maryland', 'America/New_York'],
	['massachusetts', 'America/New_York'],
	['michigan', 'America/New_York'],
	['minnesota', 'America/Chicago'],
	['mississippi', 'America/Chicago'],
	['missouri', 'America/Chicago'],
	['montana', 'America/Denver'],
	['nebraska', 'America/Chicago'],
	['nevada', 'America/Los_Angeles'],
	['ohio', 'America/New_York'],
	['oklahoma', 'America/Chicago'],
	['oregon', 'America/Los_Angeles'],
	['pennsylvania', 'America/New_York'],
	['tennessee', 'America/Chicago'],
	['texas', 'America/Chicago'],
	['utah', 'America/Denver'],
	['vermont', 'America/New_York'],
	['virginia', 'America/New_York'],
	['washington', 'America/Los_Angeles'],
	['wisconsin', 'America/Chicago'],
	['wyoming', 'America/Denver']
];

function inferTimezoneFromZipPrefix(prefix: number): string | null {
	if (!Number.isInteger(prefix) || prefix < 6 || prefix > 999) return null;

	// Puerto Rico / USVI
	if (prefix >= 6 && prefix <= 9) return 'America/Puerto_Rico';
	// Alaska
	if (prefix >= 995 && prefix <= 999) return 'America/Anchorage';
	// Hawaii
	if (prefix >= 967 && prefix <= 968) return 'Pacific/Honolulu';
	// Arizona (no DST)
	if (prefix >= 850 && prefix <= 865) return 'America/Phoenix';
	// Idaho: Southern/Central (Boise) vs Northern panhandle (Pacific)
	if (prefix >= 832 && prefix <= 837) return 'America/Boise';
	if (prefix === 838) return 'America/Los_Angeles';
	// Pacific (NV, CA, OR, WA)
	if ((prefix >= 889 && prefix <= 898) || (prefix >= 900 && prefix <= 966) || (prefix >= 970 && prefix <= 994)) {
		return 'America/Los_Angeles';
	}
	// Mountain (MT, CO, WY, UT, NM, El Paso TX, western SD/ND/NE)
	if (
		(prefix >= 575 && prefix <= 577) ||
		(prefix >= 586 && prefix <= 588) ||
		(prefix >= 590 && prefix <= 599) ||
		prefix === 693 ||
		prefix === 799 ||
		(prefix >= 800 && prefix <= 831) ||
		(prefix >= 840 && prefix <= 847) ||
		(prefix >= 870 && prefix <= 884)
	) {
		return 'America/Denver';
	}
	// Central exceptions inside Eastern-numbered states (FL panhandle, western KY/IN/MI UP, central/west TN)
	if (
		(prefix >= 324 && prefix <= 325) ||
		(prefix >= 350 && prefix <= 372) ||
		(prefix >= 380 && prefix <= 397) ||
		(prefix >= 420 && prefix <= 424) ||
		(prefix >= 463 && prefix <= 464) ||
		(prefix >= 475 && prefix <= 477) ||
		(prefix >= 498 && prefix <= 499) ||
		(prefix >= 500 && prefix <= 574) ||
		(prefix >= 580 && prefix <= 585) ||
		(prefix >= 600 && prefix <= 692) ||
		(prefix >= 700 && prefix <= 798)
	) {
		return 'America/Chicago';
	}
	// Eastern (New England, Mid-Atlantic, Southeast, OH, MI, IN, KY, East TN)
	if (
		(prefix >= 10 && prefix <= 349) ||
		(prefix >= 373 && prefix <= 379) ||
		(prefix >= 400 && prefix <= 497)
	) {
		return 'America/New_York';
	}
	return null;
}

// Infers an IANA timezone from a US street/city/state/ZIP address string.
// Checks 5-digit US ZIP codes first (preferring the last match to avoid street numbers),
// then US full state names and state abbreviations.
export function inferTimezoneFromAddress(address: string): string | null {
	const raw = (address || '').trim();
	if (!raw) return null;

	// 1. Prefer the last 5-digit US ZIP code in the address (avoids matching leading street numbers).
	const zipMatches = [...raw.matchAll(/(?:^|[\s,])(\d{5})(?:-\d{4})?(?=$|[\s,])/g)];
	for (let i = zipMatches.length - 1; i >= 0; i--) {
		const zip = zipMatches[i][1];
		const prefix = Number(zip.slice(0, 3));
		const tz = inferTimezoneFromZipPrefix(prefix);
		if (tz) return tz;
	}

	// 2. Match explicit uppercase 2-letter state code or comma-preceded 2-letter state code.
	const abbrMatches = [
		...raw.matchAll(/(?:,\s*|\s+)([A-Z]{2})(?=\s+\d{5}|\s*,|\s*$)/g),
		...raw.matchAll(/,\s*([A-Za-z]{2})(?=\s*,|\s*$)/g)
	];
	for (let i = abbrMatches.length - 1; i >= 0; i--) {
		const code = abbrMatches[i][1].toUpperCase();
		if (Object.prototype.hasOwnProperty.call(US_STATE_ABBR_TO_TZ, code)) {
			return US_STATE_ABBR_TO_TZ[code];
		}
	}

	// 3. Match full US state names (case-insensitive word boundaries).
	const lower = raw.toLowerCase();
	for (const [name, tz] of US_STATE_NAME_TO_TZ) {
		const re = new RegExp(`\\b${name.replace(/\s+/g, '\\s+')}\\b`);
		if (re.test(lower)) {
			return tz;
		}
	}

	return null;
}

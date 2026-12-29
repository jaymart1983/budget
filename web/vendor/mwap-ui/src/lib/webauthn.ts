// Zero-dependency browser WebAuthn base64url <-> ArrayBuffer and credential serialization helpers.

export function isWebAuthnSupported(): boolean {
	return (
		typeof window !== 'undefined' &&
		typeof window.PublicKeyCredential !== 'undefined' &&
		typeof navigator !== 'undefined' &&
		typeof navigator.credentials !== 'undefined' &&
		typeof navigator.credentials.get === 'function' &&
		typeof navigator.credentials.create === 'function'
	);
}

export function base64urlToBuffer(base64url: string): ArrayBuffer {
	const padded = base64url.replace(/-/g, '+').replace(/_/g, '/');
	const padLen = (4 - (padded.length % 4)) % 4;
	const binary = atob(padded + '='.repeat(padLen));
	const bytes = new Uint8Array(binary.length);
	for (let i = 0; i < binary.length; i++) {
		bytes[i] = binary.charCodeAt(i);
	}
	return bytes.buffer;
}

export function bufferToBase64url(input: ArrayBuffer | Uint8Array): string {
	const bytes = input instanceof Uint8Array ? input : new Uint8Array(input);
	let binary = '';
	for (let i = 0; i < bytes.length; i++) {
		binary += String.fromCharCode(bytes[i]);
	}
	return btoa(binary).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/g, '');
}

interface RawDescriptor {
	id: string;
	type: PublicKeyCredentialType;
	transports?: AuthenticatorTransport[];
}

interface RawCreationPublicKey {
	challenge: string;
	rp: PublicKeyCredentialRpEntity;
	user: {
		id: string;
		name: string;
		displayName: string;
	};
	pubKeyCredParams: PublicKeyCredentialParameters[];
	timeout?: number;
	excludeCredentials?: RawDescriptor[];
	authenticatorSelection?: AuthenticatorSelectionCriteria;
	attestation?: AttestationConveyancePreference;
	extensions?: AuthenticationExtensionsClientInputs;
}

interface RawRequestPublicKey {
	challenge: string;
	timeout?: number;
	rpId?: string;
	allowCredentials?: RawDescriptor[];
	userVerification?: UserVerificationRequirement;
	extensions?: AuthenticationExtensionsClientInputs;
}

export function prepareCreationOptions(raw: RawCreationPublicKey): PublicKeyCredentialCreationOptions {
	return {
		...raw,
		challenge: base64urlToBuffer(raw.challenge),
		user: {
			...raw.user,
			id: base64urlToBuffer(raw.user.id)
		},
		excludeCredentials: (raw.excludeCredentials || []).map((c) => ({
			...c,
			id: base64urlToBuffer(c.id)
		}))
	};
}

export function prepareRequestOptions(raw: RawRequestPublicKey): PublicKeyCredentialRequestOptions {
	return {
		...raw,
		challenge: base64urlToBuffer(raw.challenge),
		allowCredentials: (raw.allowCredentials || []).map((c) => ({
			...c,
			id: base64urlToBuffer(c.id)
		}))
	};
}

export function serializeRegistrationCredential(cred: PublicKeyCredential): Record<string, unknown> {
	const resp = cred.response as AuthenticatorAttestationResponse;
	const transports = typeof resp.getTransports === 'function' ? resp.getTransports() : undefined;
	return {
		id: cred.id,
		rawId: bufferToBase64url(cred.rawId),
		type: cred.type,
		authenticatorAttachment: cred.authenticatorAttachment || undefined,
		response: {
			clientDataJSON: bufferToBase64url(resp.clientDataJSON),
			attestationObject: bufferToBase64url(resp.attestationObject),
			...(transports ? { transports } : {})
		},
		clientExtensionResults:
			typeof cred.getClientExtensionResults === 'function' ? cred.getClientExtensionResults() : {}
	};
}

export function serializeAssertionCredential(cred: PublicKeyCredential): Record<string, unknown> {
	const resp = cred.response as AuthenticatorAssertionResponse;
	return {
		id: cred.id,
		rawId: bufferToBase64url(cred.rawId),
		type: cred.type,
		authenticatorAttachment: cred.authenticatorAttachment || undefined,
		response: {
			clientDataJSON: bufferToBase64url(resp.clientDataJSON),
			authenticatorData: bufferToBase64url(resp.authenticatorData),
			signature: bufferToBase64url(resp.signature),
			userHandle: resp.userHandle ? bufferToBase64url(resp.userHandle) : null
		},
		clientExtensionResults:
			typeof cred.getClientExtensionResults === 'function' ? cred.getClientExtensionResults() : {}
	};
}

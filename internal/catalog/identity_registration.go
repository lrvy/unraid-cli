package catalog

// Unraid API 4.37.12 RegistrationState plus the 7.4.1 WebUI's unregistered
// tier, used when emhttp has not supplied a more specific failure code.
const RegistrationStatePattern = `^(TRIAL|BASIC|PLUS|PRO|STARTER|UNLEASHED|LIFETIME|UNREGISTERED|EEXPIRED|EGUID1?|ETRIAL|ENOKEYFILE[12]?|ENOFLASH[1-7]?|EBLACKLISTED[12]?|ENOCONN)$`

package postgres

func (s *Devices) SetDeviceCreateHookForTest(h func(string) error) { s.deviceCreateHook = h }

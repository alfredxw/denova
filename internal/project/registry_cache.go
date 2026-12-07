package project

// The Registry remains canonical. Compare its bytes on every read so external
// edits, even with unchanged size/timestamps, are observed immediately. Only
// decoding and normalization are cached; availability and path checks stay live.
type registryReadCache struct {
	raw  []byte
	data registryData
}

func cloneRecord(record Record) Record {
	if archived := record.ArchivedAt; archived != nil {
		value := *archived
		record.ArchivedAt = &value
	}
	return record
}

// Mutations receive owned slices and cannot alter the cached durable snapshot
// before their atomic save succeeds.
func cloneRegistryData(data registryData) registryData {
	data.Projects = append([]Record(nil), data.Projects...)
	for index := range data.Projects {
		data.Projects[index] = cloneRecord(data.Projects[index])
	}
	data.Order = append([]string(nil), data.Order...)
	return data
}

type preparedProjectStore struct {
	layout  Layout
	receipt string
}
